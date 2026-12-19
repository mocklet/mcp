// Package uploads stores HAR files that reach the remote MCP server by
// upload link, and large HAR downloads, in S3-compatible storage, a local
// directory or memory, and signs the URLs that move them.
package uploads

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// ErrNotFound is returned for a missing object.
var ErrNotFound = errors.New("object not found")

// ErrExists is returned when a create-only put finds the object.
var ErrExists = errors.New("object already exists")

// Meta is stored with every object.
type Meta struct {
	// Owner is an opaque tag of the principal that may use the object.
	Owner  string `json:"owner"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Store keeps objects by key. Keys are relative ("u/<id>.har").
type Store interface {
	// Create stores data under key; it fails with ErrExists when the key
	// is taken, which makes upload links single use.
	Create(ctx context.Context, key string, data []byte, meta Meta) error
	Get(ctx context.Context, key string) ([]byte, Meta, error)
	Delete(ctx context.Context, key string) error
	// Sweep deletes objects last modified before cutoff and reports how
	// many it deleted. Concurrent sweeps are safe.
	Sweep(ctx context.Context, cutoff time.Time) (int, error)
}

// MemoryStore keeps objects in process memory (single replica, tests).
type MemoryStore struct {
	mu      sync.Mutex
	objects map[string]memObject
}

type memObject struct {
	data    []byte
	meta    Meta
	created time.Time
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore { return &MemoryStore{objects: map[string]memObject{}} }

func (s *MemoryStore) Create(_ context.Context, key string, data []byte, meta Meta) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.objects[key]; ok {
		return ErrExists
	}
	s.objects[key] = memObject{data: bytes.Clone(data), meta: meta, created: time.Now()}
	return nil
}

func (s *MemoryStore) Get(_ context.Context, key string) ([]byte, Meta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[key]
	if !ok {
		return nil, Meta{}, ErrNotFound
	}
	return bytes.Clone(o.data), o.meta, nil
}

func (s *MemoryStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, key)
	return nil
}

func (s *MemoryStore) Sweep(_ context.Context, cutoff time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, o := range s.objects {
		if o.created.Before(cutoff) {
			delete(s.objects, k)
			n++
		}
	}
	return n, nil
}

// FileStore keeps objects as files under a directory, with the metadata in
// a JSON sidecar. Use it with a single replica.
type FileStore struct {
	dir string
}

// NewFileStore creates dir if needed.
func NewFileStore(dir string) (*FileStore, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("upload dir: %w", err)
	}
	return &FileStore{dir: dir}, nil
}

func (s *FileStore) path(key string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(key))
	if clean != filepath.FromSlash(key) || strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return "", fmt.Errorf("invalid key %q", key)
	}
	return filepath.Join(s.dir, clean), nil
}

func (s *FileStore) Create(_ context.Context, key string, data []byte, meta Meta) error {
	p, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // p is built from a validated key under s.dir
	if errors.Is(err, fs.ErrExist) {
		return ErrExists
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(p)
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	b, _ := json.Marshal(meta)
	return os.WriteFile(p+".meta", b, 0o600)
}

func (s *FileStore) Get(_ context.Context, key string) ([]byte, Meta, error) {
	p, err := s.path(key)
	if err != nil {
		return nil, Meta{}, err
	}
	data, err := os.ReadFile(p) //nolint:gosec // validated key
	if errors.Is(err, fs.ErrNotExist) {
		return nil, Meta{}, ErrNotFound
	}
	if err != nil {
		return nil, Meta{}, err
	}
	var meta Meta
	b, err := os.ReadFile(p + ".meta") //nolint:gosec // validated key
	if err != nil {
		return nil, Meta{}, ErrNotFound
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, Meta{}, err
	}
	return data, meta, nil
}

func (s *FileStore) Delete(_ context.Context, key string) error {
	p, err := s.path(key)
	if err != nil {
		return err
	}
	for _, f := range []string{p, p + ".meta"} {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Sweep deletes old objects. Only the u/ and d/ subdirectories are walked,
// so other files under MCP_UPLOAD_DIR are never touched.
func (s *FileStore) Sweep(_ context.Context, cutoff time.Time) (int, error) {
	n := 0
	for _, sub := range []string{"u", "d"} {
		err := filepath.WalkDir(filepath.Join(s.dir, sub), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			if info.ModTime().Before(cutoff) {
				if err := os.Remove(p); err == nil && !strings.HasSuffix(p, ".meta") {
					n++
				}
			}
			return nil
		})
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// S3Config uses the variable names of the Mocklet server (S3_*).
type S3Config struct {
	Endpoint, Bucket, Region, AccessKeyID, SecretAccessKey string
	// Prefix is prepended to every key ("mcp-uploads/").
	Prefix string
}

// S3Store keeps objects in an S3-compatible bucket under a prefix, with
// the metadata as x-amz-meta-* headers.
type S3Store struct {
	client *minio.Client
	bucket string
	prefix string
}

// NewS3Store connects to the bucket. All five S3 settings are required.
func NewS3Store(cfg S3Config) (*S3Store, error) {
	var missing []string
	for name, v := range map[string]string{"S3_ENDPOINT": cfg.Endpoint, "S3_BUCKET": cfg.Bucket, "S3_REGION": cfg.Region, "S3_ACCESS_KEY_ID": cfg.AccessKeyID, "S3_SECRET_ACCESS_KEY": cfg.SecretAccessKey} {
		if strings.TrimSpace(v) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, fmt.Errorf("MCP_UPLOAD_STORAGE=s3 needs %s", strings.Join(missing, ", "))
	}
	prefix := strings.Trim(strings.TrimSpace(cfg.Prefix), "/")
	if prefix == "" {
		return nil, errors.New("MCP_UPLOAD_PREFIX must not be empty with S3 storage: the sweeper deletes old objects under it")
	}
	// The sweeper lists by prefix: "mcp-uploads" must not match "mcp-uploads-old/".
	cfg.Prefix = prefix + "/"
	endpoint := strings.TrimSpace(cfg.Endpoint)
	secure := true
	switch {
	case strings.HasPrefix(endpoint, "http://"):
		secure = false
		endpoint = strings.TrimPrefix(endpoint, "http://")
	case strings.HasPrefix(endpoint, "https://"):
		endpoint = strings.TrimPrefix(endpoint, "https://")
	}
	endpoint = strings.TrimRight(endpoint, "/")
	client, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(strings.TrimSpace(cfg.AccessKeyID), strings.TrimSpace(cfg.SecretAccessKey), ""),
		Secure: secure,
		Region: strings.TrimSpace(cfg.Region),
	})
	if err != nil {
		return nil, fmt.Errorf("s3: %w", err)
	}
	return &S3Store{client: client, bucket: strings.TrimSpace(cfg.Bucket), prefix: cfg.Prefix}, nil
}

func (s *S3Store) Create(ctx context.Context, key string, data []byte, meta Meta) error {
	opts := minio.PutObjectOptions{
		ContentType: "application/json",
		UserMetadata: map[string]string{
			"Owner":  meta.Owner,
			"Sha256": meta.SHA256,
		},
	}
	opts.SetMatchETagExcept("*")
	_, err := s.client.PutObject(ctx, s.bucket, s.prefix+key, bytes.NewReader(data), int64(len(data)), opts)
	if err != nil {
		resp := minio.ToErrorResponse(err)
		if resp.StatusCode == 412 || resp.Code == "PreconditionFailed" {
			return ErrExists
		}
		return fmt.Errorf("s3 put: %w", err)
	}
	return nil
}

func (s *S3Store) Get(ctx context.Context, key string) ([]byte, Meta, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, s.prefix+key, minio.GetObjectOptions{})
	if err != nil {
		return nil, Meta{}, s3Err(err)
	}
	defer obj.Close() //nolint:errcheck
	info, err := obj.Stat()
	if err != nil {
		return nil, Meta{}, s3Err(err)
	}
	data, err := io.ReadAll(obj)
	if err != nil {
		return nil, Meta{}, s3Err(err)
	}
	meta := Meta{Owner: info.UserMetadata["Owner"], SHA256: info.UserMetadata["Sha256"], Size: info.Size}
	return data, meta, nil
}

func (s *S3Store) Delete(ctx context.Context, key string) error {
	err := s.client.RemoveObject(ctx, s.bucket, s.prefix+key, minio.RemoveObjectOptions{})
	if err != nil && !errors.Is(s3Err(err), ErrNotFound) {
		return fmt.Errorf("s3 delete: %w", err)
	}
	return nil
}

func (s *S3Store) Sweep(ctx context.Context, cutoff time.Time) (int, error) {
	n := 0
	for obj := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: s.prefix, Recursive: true}) {
		if obj.Err != nil {
			return n, fmt.Errorf("s3 list: %w", obj.Err)
		}
		if obj.LastModified.Before(cutoff) {
			if err := s.client.RemoveObject(ctx, s.bucket, obj.Key, minio.RemoveObjectOptions{}); err == nil {
				n++
			}
		}
	}
	return n, nil
}

func s3Err(err error) error {
	resp := minio.ToErrorResponse(err)
	if resp.StatusCode == 404 || resp.Code == "NoSuchKey" {
		return ErrNotFound
	}
	return err
}
