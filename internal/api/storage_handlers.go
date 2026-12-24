package api

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"signalmedia.live/encoroute/internal/ids"
	"signalmedia.live/encoroute/internal/storage"
	"signalmedia.live/encoroute/internal/store"
)

// storageView is the API shape of a storage target: secrets are never returned.
type storageView struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	Endpoint       string `json:"endpoint,omitempty"`
	Region         string `json:"region,omitempty"`
	Bucket         string `json:"bucket,omitempty"`
	PathPrefix     string `json:"path_prefix"`
	ForcePathStyle bool   `json:"force_path_style"`
	AccessKeyHint  string `json:"access_key_hint,omitempty"`
	HasSecretKey   bool   `json:"has_secret_key"`
	PublicBaseURL  string `json:"public_base_url,omitempty"`
	IsDefault      bool   `json:"is_default"`
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

func aadAccess(id string) string { return storage.AccessKeyAAD(id) }
func aadSecret(id string) string { return storage.SecretKeyAAD(id) }

func (s *Server) view(t *store.StorageTarget) storageView {
	v := storageView{ID: t.ID, Name: t.Name, Kind: t.Kind, Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket,
		PathPrefix: t.PathPrefix, ForcePathStyle: t.ForcePathStyle, HasSecretKey: len(t.SecretKeyEnc) > 0,
		PublicBaseURL: t.PublicBaseURL, IsDefault: t.IsDefault, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt}
	if ak, err := s.Box.OpenString(t.AccessKeyEnc, aadAccess(t.ID)); err == nil && ak != "" {
		if len(ak) > 4 {
			v.AccessKeyHint = "…" + ak[len(ak)-4:]
		} else {
			v.AccessKeyHint = "…"
		}
	}
	return v
}

func (s *Server) listStorage(w http.ResponseWriter, r *http.Request) {
	ts, err := s.Store.ListStorageTargets(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]storageView, 0, len(ts))
	for _, t := range ts {
		out = append(out, s.view(t))
	}
	writeJSON(w, http.StatusOK, List[storageView]{Data: out})
}

func (s *Server) getStorage(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.GetStorageTarget(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "storage target")
		return
	}
	writeJSON(w, http.StatusOK, s.view(t))
}

type storageRequest struct {
	Name           *string `json:"name"`
	Kind           *string `json:"kind"`
	Endpoint       *string `json:"endpoint"`
	Region         *string `json:"region"`
	Bucket         *string `json:"bucket"`
	PathPrefix     *string `json:"path_prefix"`
	ForcePathStyle *bool   `json:"force_path_style"`
	AccessKey      *string `json:"access_key"`
	SecretKey      *string `json:"secret_key"`
	PublicBaseURL  *string `json:"public_base_url"`
	IsDefault      *bool   `json:"is_default"`
}

// apply merges a request into t and validates the result.
func (s *Server) apply(t *store.StorageTarget, req storageRequest) error {
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&t.Name, req.Name)
	set(&t.Kind, req.Kind)
	set(&t.Endpoint, req.Endpoint)
	set(&t.Region, req.Region)
	set(&t.Bucket, req.Bucket)
	set(&t.PathPrefix, req.PathPrefix)
	set(&t.PublicBaseURL, req.PublicBaseURL)
	if req.ForcePathStyle != nil {
		t.ForcePathStyle = *req.ForcePathStyle
	}
	if req.IsDefault != nil {
		t.IsDefault = *req.IsDefault
	}
	if req.AccessKey != nil {
		t.AccessKeyEnc = s.Box.SealString(strings.TrimSpace(*req.AccessKey), aadAccess(t.ID))
		t.KeyID = s.Box.KeyID()
	}
	if req.SecretKey != nil {
		t.SecretKeyEnc = s.Box.SealString(*req.SecretKey, aadSecret(t.ID))
		t.KeyID = s.Box.KeyID()
	}
	t.PathPrefix = strings.Trim(t.PathPrefix, "/")

	if t.Name == "" {
		return errors.New("name is required")
	}
	if strings.Contains(t.PathPrefix, "..") {
		return errors.New("path_prefix must not contain '..'")
	}
	switch t.Kind {
	case "local":
		t.Endpoint, t.Region, t.Bucket, t.AccessKeyEnc, t.SecretKeyEnc = "", "", "", nil, nil
	case "s3":
		if !strings.HasPrefix(t.Endpoint, "http://") && !strings.HasPrefix(t.Endpoint, "https://") {
			return errors.New("endpoint must be an http(s) URL, e.g. https://s3.amazonaws.com")
		}
		// Trim what gets pasted along with a name (spaces, "Bucket:" style colons, slashes).
		t.Bucket = strings.Trim(strings.TrimSpace(t.Bucket), ":/ ")
		if t.Bucket == "" {
			return errors.New("bucket is required")
		}
		if !bucketName.MatchString(t.Bucket) {
			return fmt.Errorf("bucket %q is not a valid name: use 3–63 letters, digits, dots or hyphens, starting and ending with a letter or digit", t.Bucket)
		}
	default:
		return errors.New("kind must be local or s3")
	}
	return nil
}

var bucketName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.\-_]{1,61}[A-Za-z0-9]$`)

func (s *Server) createStorage(w http.ResponseWriter, r *http.Request) {
	var req storageRequest
	if !s.decode(w, r, &req) {
		return
	}
	t := &store.StorageTarget{ID: ids.New()}
	if err := s.apply(t, req); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Store.SaveStorageTarget(r.Context(), t, true); err != nil {
		s.storeErr(w, r, err, "storage target")
		return
	}
	s.audit(r, "storage_target.create", "storage_target", t.ID, map[string]any{"name": t.Name, "kind": t.Kind, "bucket": t.Bucket})
	writeJSON(w, http.StatusCreated, s.view(t))
}

func (s *Server) updateStorage(w http.ResponseWriter, r *http.Request) {
	var req storageRequest
	if !s.decode(w, r, &req) {
		return
	}
	t, err := s.Store.GetStorageTarget(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "storage target")
		return
	}
	if err := s.apply(t, req); err != nil {
		s.fail(w, r, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := s.Store.SaveStorageTarget(r.Context(), t, false); err != nil {
		s.storeErr(w, r, err, "storage target")
		return
	}
	changed := []string{}
	for name, v := range map[string]bool{"name": req.Name != nil, "kind": req.Kind != nil, "endpoint": req.Endpoint != nil,
		"bucket": req.Bucket != nil, "credentials": req.AccessKey != nil || req.SecretKey != nil, "is_default": req.IsDefault != nil} {
		if v {
			changed = append(changed, name)
		}
	}
	s.audit(r, "storage_target.update", "storage_target", t.ID, map[string]any{"changed": changed})
	writeJSON(w, http.StatusOK, s.view(t))
}

func (s *Server) deleteStorage(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.Store.DeleteStorageTarget(r.Context(), id); err != nil {
		s.storeErr(w, r, err, "storage target")
		return
	}
	s.audit(r, "storage_target.delete", "storage_target", id, nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) testStorage(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.GetStorageTarget(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.storeErr(w, r, err, "storage target")
		return
	}
	var checkErr error
	switch t.Kind {
	case "local":
		dir, err := storage.LocalDir(s.StorageRoot, t.PathPrefix)
		if err == nil {
			err = storage.CheckLocal(dir)
		}
		checkErr = err
	case "s3":
		ak, err1 := s.Box.OpenString(t.AccessKeyEnc, aadAccess(t.ID))
		sk, err2 := s.Box.OpenString(t.SecretKeyEnc, aadSecret(t.ID))
		if err := errors.Join(err1, err2); err != nil {
			s.internal(w, r, err)
			return
		}
		checkErr = storage.CheckS3(r.Context(), storage.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket,
			Prefix: t.PathPrefix, AccessKey: ak, SecretKey: sk, PathStyle: t.ForcePathStyle})
	}
	if checkErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": checkErr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
