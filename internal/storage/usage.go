package storage

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
)

// Usage is the size of a set of files or objects.
type Usage struct {
	Bytes int64 `json:"bytes"`
	Files int64 `json:"files"`
}

// DirUsage sizes each top-level entry under root (a folder's whole tree, or a single file). Files
// with several hard links are counted once, for the first entry they're found in.
func DirUsage(ctx context.Context, root string) (map[string]Usage, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	seen := map[fileKey]bool{}
	out := make(map[string]Usage, len(entries))
	for _, e := range entries {
		var u Usage
		err := filepath.WalkDir(filepath.Join(root, e.Name()), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // a file removed mid-walk (DVR ring, uploads) is skipped, not fatal
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() || !d.Type().IsRegular() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			if k, ok := keyOf(info); ok {
				if seen[k] {
					return nil
				}
				seen[k] = true
			}
			u.Bytes += info.Size()
			u.Files++
			return nil
		})
		if err != nil {
			return nil, err
		}
		out[e.Name()] = u
	}
	return out, nil
}

// BucketGroup is the usage of the objects under one top-level folder of a target's prefix.
type BucketGroup struct {
	Name    string `json:"name"`
	Bytes   int64  `json:"bytes"`
	Objects int64  `json:"objects"`
}

// BucketUsage is what an S3 target holds under its prefix.
type BucketUsage struct {
	Bytes     int64         `json:"bytes"`
	Objects   int64         `json:"objects"`
	Groups    []BucketGroup `json:"groups"`
	Truncated bool          `json:"truncated,omitempty"` // stopped at maxObjects or the time limit
}

// S3Usage lists every object under the target's prefix and adds up their sizes, grouped by the
// first folder below the prefix. Listing returns 1,000 objects a request, so maxObjects bounds the
// number of requests (some providers charge for them).
func S3Usage(ctx context.Context, c S3Config, maxObjects int64) (BucketUsage, error) {
	var u BucketUsage
	cl, err := NewS3Client(c)
	if err != nil {
		return u, err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	prefix := strings.TrimLeft(c.Prefix, "/")
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	groups := map[string]*BucketGroup{}
	for obj := range cl.ListObjects(ctx, c.Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if obj.Err != nil {
			if ctx.Err() != nil && u.Objects > 0 {
				u.Truncated = true
				break
			}
			return u, obj.Err
		}
		rel := strings.TrimPrefix(obj.Key, prefix)
		name := "(top level)"
		if i := strings.IndexByte(rel, '/'); i > 0 {
			name = rel[:i]
		}
		g := groups[name]
		if g == nil {
			g = &BucketGroup{Name: name}
			groups[name] = g
		}
		g.Bytes += obj.Size
		g.Objects++
		u.Bytes += obj.Size
		u.Objects++
		if maxObjects > 0 && u.Objects >= maxObjects {
			u.Truncated = true
			break
		}
	}
	for _, g := range groups {
		u.Groups = append(u.Groups, *g)
	}
	sort.Slice(u.Groups, func(i, j int) bool { return u.Groups[i].Bytes > u.Groups[j].Bytes })
	return u, nil
}
