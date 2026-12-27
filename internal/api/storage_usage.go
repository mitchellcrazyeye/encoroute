package api

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"signalmedia.live/encoroute/internal/storage"
	"signalmedia.live/encoroute/internal/store"
)

// How long usage figures are reused. Bucket listings cost requests (Backblaze bills them beyond a
// free daily allowance), so they are cached longer; the page's Refresh button bypasses both.
const (
	localUsageTTL  = 30 * time.Second
	bucketUsageTTL = 10 * time.Minute
	bucketMaxObjs  = 2_000_000
)

// What each folder in the data directory holds, in the order the page lists them.
var dataCategories = []struct{ key, label string }{
	{"recordings", "Recordings"},
	{"media", "Media library"},
	{"dvr", "Live DVR buffer"},
	{"dvr-archive", "DVR archive waiting to upload"},
	{"timelapse", "Timelapse frames"},
	{"timelapse-exports", "Timelapse exports"},
	{"clips", "Clips"},
	{"storage", "Local storage targets"},
	{"slates", "Slates"},
	{"database", "Database"},
	{"other", "Other"},
}

type usageCategory struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Bytes int64  `json:"bytes"`
	Files int64  `json:"files"`
}

type diskUsage struct {
	Total int64 `json:"total"`
	Free  int64 `json:"free"`
	Used  int64 `json:"used"` // by everything on the disk, Encoroute or not
}

type localUsage struct {
	Bytes      int64           `json:"bytes"`
	Categories []usageCategory `json:"categories"`
	ScannedAt  int64           `json:"scanned_at"`
}

type targetUsage struct {
	ID        string                `json:"id"`
	Name      string                `json:"name"`
	Kind      string                `json:"kind"`
	Location  string                `json:"location"`
	Bytes     int64                 `json:"bytes"`
	Objects   int64                 `json:"objects"`
	Groups    []storage.BucketGroup `json:"groups"`
	Truncated bool                  `json:"truncated,omitempty"`
	Error     string                `json:"error,omitempty"`
	ScannedAt int64                 `json:"scanned_at"`
}

type storageUsage struct {
	Disk    *diskUsage    `json:"disk"`
	Local   localUsage    `json:"local"`
	Targets []targetUsage `json:"targets"`
}

var usageCache struct {
	mu      sync.Mutex
	local   *localUsage
	targets map[string]targetUsage // by target id; dropped when the target's settings change
}

func (s *Server) dataDir() string { return filepath.Dir(s.StorageRoot) }

func (s *Server) storageUsage(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1"
	ctx := r.Context()
	out := storageUsage{Targets: []targetUsage{}}
	if total, free, ok := storage.DiskSpace(s.dataDir()); ok {
		out.Disk = &diskUsage{Total: total, Free: free, Used: total - free}
	}
	lu, err := s.localUsage(ctx, refresh)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out.Local = lu

	ts, err := s.Store.ListStorageTargets(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// Buckets are listed in parallel: one slow provider shouldn't hold up the others.
	out.Targets = make([]targetUsage, len(ts))
	var wg sync.WaitGroup
	for i, t := range ts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out.Targets[i] = s.targetUsage(ctx, t, refresh, lu)
		}()
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) localUsage(ctx context.Context, refresh bool) (localUsage, error) {
	usageCache.mu.Lock()
	c := usageCache.local
	usageCache.mu.Unlock()
	if c != nil && !refresh && time.Since(time.UnixMilli(c.ScannedAt)) < localUsageTTL {
		return *c, nil
	}
	dirs, err := storage.DirUsage(ctx, s.dataDir())
	if err != nil {
		return localUsage{}, err
	}
	sums := map[string]storage.Usage{}
	for name, u := range dirs {
		key := name
		switch {
		case strings.HasPrefix(name, "encoroute.db"):
			key = "database"
		case !knownCategory(name):
			key = "other"
		}
		v := sums[key]
		v.Bytes += u.Bytes
		v.Files += u.Files
		sums[key] = v
	}
	lu := localUsage{ScannedAt: time.Now().UnixMilli(), Categories: []usageCategory{}}
	for _, c := range dataCategories {
		u := sums[c.key]
		lu.Bytes += u.Bytes
		lu.Categories = append(lu.Categories, usageCategory{Key: c.key, Label: c.label, Bytes: u.Bytes, Files: u.Files})
	}
	usageCache.mu.Lock()
	usageCache.local = &lu
	usageCache.mu.Unlock()
	return lu, nil
}

func knownCategory(name string) bool {
	for _, c := range dataCategories {
		if c.key == name {
			return true
		}
	}
	return false
}

func (s *Server) targetUsage(ctx context.Context, t *store.StorageTarget, refresh bool, lu localUsage) targetUsage {
	tu := targetUsage{ID: t.ID, Name: t.Name, Kind: t.Kind, Groups: []storage.BucketGroup{}, ScannedAt: time.Now().UnixMilli()}
	switch t.Kind {
	case "local":
		tu.Location = "data/storage/" + t.PathPrefix
		dir, err := storage.LocalDir(s.StorageRoot, t.PathPrefix)
		if err != nil {
			tu.Error = err.Error()
			return tu
		}
		dirs, err := storage.DirUsage(ctx, dir)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				tu.Error = "nothing stored yet"
			}
			return tu
		}
		for name, u := range dirs {
			tu.Groups = append(tu.Groups, storage.BucketGroup{Name: name, Bytes: u.Bytes, Objects: u.Files})
			tu.Bytes += u.Bytes
			tu.Objects += u.Files
		}
		sort.Slice(tu.Groups, func(i, j int) bool { return tu.Groups[i].Bytes > tu.Groups[j].Bytes })
		return tu
	case "s3":
		tu.Location = t.Bucket + "/" + t.PathPrefix
		key := t.ID + "@" + time.UnixMilli(t.UpdatedAt).String()
		usageCache.mu.Lock()
		c, ok := usageCache.targets[key]
		usageCache.mu.Unlock()
		if ok && !refresh && time.Since(time.UnixMilli(c.ScannedAt)) < bucketUsageTTL {
			return c
		}
		ak, err1 := s.Box.OpenString(t.AccessKeyEnc, aadAccess(t.ID))
		sk, err2 := s.Box.OpenString(t.SecretKeyEnc, aadSecret(t.ID))
		if err := errors.Join(err1, err2); err != nil {
			tu.Error = "stored credentials can't be read"
			return tu
		}
		// Not tied to the request: a listing that outlives a closed tab still fills the cache.
		u, err := storage.S3Usage(context.WithoutCancel(ctx), storage.S3Config{Endpoint: t.Endpoint, Region: t.Region,
			Bucket: t.Bucket, Prefix: t.PathPrefix, AccessKey: ak, SecretKey: sk, PathStyle: t.ForcePathStyle}, bucketMaxObjs)
		if err != nil {
			tu.Error = err.Error()
			return tu // errors aren't cached, so the next look retries
		}
		tu.Bytes, tu.Objects, tu.Groups, tu.Truncated = u.Bytes, u.Objects, u.Groups, u.Truncated
		if tu.Groups == nil {
			tu.Groups = []storage.BucketGroup{}
		}
		usageCache.mu.Lock()
		if usageCache.targets == nil {
			usageCache.targets = map[string]targetUsage{}
		}
		usageCache.targets[key] = tu
		usageCache.mu.Unlock()
	}
	return tu
}
