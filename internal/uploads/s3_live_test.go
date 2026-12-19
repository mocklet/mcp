//go:build s3live

package uploads

import (
	"context"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
)

func TestS3Live(t *testing.T) {
	s, err := NewS3Store(S3Config{Endpoint: "http://127.0.0.1:19900", Bucket: "har", Region: "us-east-1", AccessKeyID: "minioadmin", SecretAccessKey: "minioadmin", Prefix: "mcp-uploads/"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_ = s.client.MakeBucket(ctx, "har", minio.MakeBucketOptions{})
	_, _ = s.client.PutObject(ctx, "har", "other/keep.har", nil, 0, minio.PutObjectOptions{})
	if err := s.Create(ctx, "u/x.har", []byte(`{"a":1}`), Meta{Owner: "own", SHA256: "abc"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, "u/x.har", []byte(`{}`), Meta{}); err != ErrExists {
		t.Fatalf("second create: %v", err)
	}
	data, meta, err := s.Get(ctx, "u/x.har")
	if err != nil || string(data) != `{"a":1}` || meta.Owner != "own" || meta.SHA256 != "abc" {
		t.Fatalf("get: %s %+v %v", data, meta, err)
	}
	if _, _, err := s.Get(ctx, "u/missing.har"); err != ErrNotFound {
		t.Fatalf("missing: %v", err)
	}
	n, err := s.Sweep(ctx, time.Now().Add(time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("sweep %d %v", n, err)
	}
	if _, err := s.client.StatObject(ctx, "har", "other/keep.har", minio.StatObjectOptions{}); err != nil {
		t.Fatalf("sweep touched objects outside the prefix: %v", err)
	}
	if err := s.Delete(ctx, "u/x.har"); err != nil {
		t.Fatal(err)
	}
}
