package uploads

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func newService(t *testing.T, store Store) (*Service, *httptest.Server) {
	t.Helper()
	s := &Service{Store: store, Key: []byte(strings.Repeat("k", 32)), MaxBytes: 64, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /uploads/{id}", s.HandlePut)
	mux.HandleFunc("GET /downloads/{id}", s.HandleGet)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	s.BaseURL = ts.URL
	return s, ts
}

func put(t *testing.T, u, body string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, u, strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func stores(t *testing.T) map[string]Store {
	fsStore, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return map[string]Store{"memory": NewMemoryStore(), "filesystem": fsStore}
}

func TestUploadLifecycle(t *testing.T) {
	for name, store := range stores(t) {
		t.Run(name, func(t *testing.T) {
			s, _ := newService(t, store)
			up := s.NewUpload("user:1")
			if !strings.HasPrefix(up.UploadID, "upl_") || up.Method != "PUT" || up.MaxBytes != 64 || !strings.Contains(up.Command, up.UploadURL) {
				t.Fatalf("upload = %+v", up)
			}
			if code := put(t, up.UploadURL, `{"log":{}}`); code != http.StatusCreated {
				t.Fatalf("put: %d", code)
			}
			if code := put(t, up.UploadURL, `{"log":{}}`); code != http.StatusConflict {
				t.Fatalf("second put: %d", code)
			}
			ctx := context.Background()
			if _, err := s.Take(ctx, up.UploadID, "user:2"); err != ErrUnknownUpload {
				t.Fatalf("other principal: %v", err)
			}
			data, err := s.Take(ctx, up.UploadID, "user:1")
			if err != nil || string(data) != `{"log":{}}` {
				t.Fatalf("take: %q %v", data, err)
			}
			s.Consume(ctx, up.UploadID)
			if _, err := s.Take(ctx, up.UploadID, "user:1"); err != ErrUnknownUpload {
				t.Fatalf("after consume: %v", err)
			}
		})
	}
}

func TestUploadRejections(t *testing.T) {
	s, _ := newService(t, NewMemoryStore())
	up := s.NewUpload("user:1")
	u, _ := url.Parse(up.UploadURL)
	q := u.Query()

	tampered := *u
	q2 := u.Query()
	q2.Set("o", s.OwnerTag("user:2"))
	tampered.RawQuery = q2.Encode()
	cases := map[string]struct {
		url, body string
		want      int
	}{
		"bad signature":  {tampered.String(), `{}`, http.StatusForbidden},
		"other id":       {strings.Replace(up.UploadURL, u.Path, "/uploads/"+strings.Repeat("0", 32), 1), `{}`, http.StatusForbidden},
		"too large":      {up.UploadURL, `{"x":"` + strings.Repeat("a", 100) + `"}`, http.StatusRequestEntityTooLarge},
		"not json":       {up.UploadURL, `not json`, http.StatusBadRequest},
		"empty":          {up.UploadURL, ``, http.StatusBadRequest},
		"path traversal": {strings.Replace(up.UploadURL, u.Path, "/uploads/..%2F..%2Fetc", 1), `{}`, http.StatusForbidden},
	}
	for name, c := range cases {
		if code := put(t, c.url, c.body); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
	}

	s.now = func() time.Time { return time.Now().Add(16 * time.Minute) }
	if code := put(t, up.UploadURL, `{}`); code != http.StatusForbidden {
		t.Fatalf("expired link: %d", code)
	}
	_ = q
}

func TestUploadRateLimit(t *testing.T) {
	s, _ := newService(t, NewMemoryStore())
	calls := 0
	s.Allow = func(context.Context, string) (bool, time.Duration) {
		calls++
		return calls <= 1, time.Second
	}
	put(t, s.NewUpload("user:1").UploadURL, `{}`)
	if code := put(t, s.NewUpload("user:1").UploadURL, `{}`); code != http.StatusTooManyRequests {
		t.Fatalf("got %d", code)
	}
}

func TestDownloadLink(t *testing.T) {
	s, _ := newService(t, NewMemoryStore())
	link, exp, err := s.NewDownload(context.Background(), []byte(`{"log":{"entries":[]}}`), "user:1")
	if err != nil || time.Until(exp) > 16*time.Minute {
		t.Fatalf("%v %v", exp, err)
	}
	resp, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != `{"log":{"entries":[]}}` {
		t.Fatalf("download: %d %s", resp.StatusCode, body)
	}
	if resp, _ := http.Get(strings.Replace(link, "sig=", "sig=x", 1)); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("tampered download: %d", resp.StatusCode)
	}
}

func TestSweep(t *testing.T) {
	for name, store := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if err := store.Create(ctx, "u/a.har", []byte("{}"), Meta{Owner: "o"}); err != nil {
				t.Fatal(err)
			}
			if n, _ := store.Sweep(ctx, time.Now().Add(-time.Hour)); n != 0 {
				t.Fatalf("swept fresh object: %d", n)
			}
			n, err := store.Sweep(ctx, time.Now().Add(time.Second))
			if err != nil || n != 1 {
				t.Fatalf("sweep: %d %v", n, err)
			}
			if _, _, err := store.Get(ctx, "u/a.har"); err != ErrNotFound {
				t.Fatalf("after sweep: %v", err)
			}
		})
	}
}

func TestFileStoreRejectsTraversal(t *testing.T) {
	fsStore, _ := NewFileStore(t.TempDir())
	if err := fsStore.Create(context.Background(), "../x", []byte("{}"), Meta{}); err == nil {
		t.Fatal("traversal accepted")
	}
}

func TestS3ConfigValidation(t *testing.T) {
	if _, err := NewS3Store(S3Config{Prefix: "mcp-uploads/"}); err == nil || !strings.Contains(err.Error(), "S3_BUCKET") {
		t.Fatalf("missing vars: %v", err)
	}
	full := S3Config{Endpoint: "https://s3.example.test", Bucket: "b", Region: "auto", AccessKeyID: "a", SecretAccessKey: "s"}
	if _, err := NewS3Store(full); err == nil {
		t.Fatal("empty prefix accepted")
	}
	full.Prefix = "mcp-uploads/"
	if _, err := NewS3Store(full); err != nil {
		t.Fatal(err)
	}
}
