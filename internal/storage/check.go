// Package storage writes recordings and clips to local disk or S3-compatible object storage
// (AWS S3, Cloudflare R2, MinIO). This step provides connection checks; the upload queue comes in Step 4.
package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"signalmedia.live/encoroute/internal/ids"
)

// AccessKeyAAD and SecretKeyAAD bind a target's sealed credentials to its row.
func AccessKeyAAD(id string) string { return "storage_targets.access_key:" + id }
func SecretKeyAAD(id string) string { return "storage_targets.secret_key:" + id }

// S3Config is a decrypted S3 target.
type S3Config struct {
	Endpoint  string // https://s3.amazonaws.com, https://<acct>.r2.cloudflarestorage.com, http://minio:9000
	Region    string
	Bucket    string
	Prefix    string
	AccessKey string
	SecretKey string
	PathStyle bool
}

// regionHost matches providers whose endpoint names the region: s3.<region>.backblazeb2.com,
// s3.<region>.amazonaws.com, s3.<region>.wasabisys.com.
var regionHost = regexp.MustCompile(`^s3[.-]([a-z0-9-]+)\.(backblazeb2\.com|amazonaws\.com|wasabisys\.com)$`)

// EffectiveRegion returns the signing region. Empty or "auto" is right for Cloudflare R2 and MinIO,
// but providers like Backblaze reject it, so for them the region is read from the endpoint host.
func EffectiveRegion(region, host string) string {
	region = strings.TrimSpace(region)
	if region != "" && region != "auto" {
		return region
	}
	if m := regionHost.FindStringSubmatch(strings.ToLower(host)); m != nil {
		return m[1]
	}
	return region
}

// NewS3Client builds a client from an endpoint URL.
func NewS3Client(c S3Config) (*minio.Client, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("endpoint must be an http(s) URL such as https://s3.amazonaws.com")
	}
	opts := &minio.Options{
		Creds:        credentials.NewStaticV4(c.AccessKey, c.SecretKey, ""),
		Secure:       u.Scheme == "https",
		Region:       EffectiveRegion(c.Region, u.Host),
		BucketLookup: minio.BucketLookupAuto,
	}
	if c.PathStyle {
		opts.BucketLookup = minio.BucketLookupPath
	}
	return minio.New(u.Host, opts)
}

// CheckS3 verifies the bucket exists and that we can write and delete an object under the prefix.
func CheckS3(ctx context.Context, c S3Config) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cl, err := NewS3Client(c)
	if err != nil {
		return err
	}
	exists, err := cl.BucketExists(ctx, c.Bucket)
	if err != nil {
		return fmt.Errorf("reach bucket: %w", err)
	}
	if !exists {
		return fmt.Errorf("bucket %q does not exist", c.Bucket)
	}
	key := path.Join(c.Prefix, ".encoroute-check-"+ids.New())
	body := []byte("encoroute storage check")
	if _, err := cl.PutObject(ctx, c.Bucket, key, bytes.NewReader(body), int64(len(body)),
		minio.PutObjectOptions{ContentType: "text/plain"}); err != nil {
		return fmt.Errorf("write test object: %w", err)
	}
	if err := cl.RemoveObject(ctx, c.Bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("delete test object: %w", err)
	}
	return nil
}

// LocalDir resolves a local target's prefix inside the storage root, refusing paths that escape it.
func LocalDir(root, prefix string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash("/" + prefix))
	if strings.Contains(prefix, "..") {
		return "", errors.New("path must not contain '..'")
	}
	return filepath.Join(root, clean), nil
}

// CheckLocal verifies the directory can be created and written.
func CheckLocal(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	f := filepath.Join(dir, ".encoroute-check-"+ids.New())
	if err := os.WriteFile(f, []byte("ok"), 0o640); err != nil {
		return fmt.Errorf("write %s: %w", dir, err)
	}
	return os.Remove(f)
}
