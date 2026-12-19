package uploads

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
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
			_, claim, err := s.Claim(ctx, up.UploadID, "user:1")
			if err != nil {
				t.Fatal(err)
			}
			s.Consume(ctx, up.UploadID, claim)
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
	full.Prefix = "/"
	if _, err := NewS3Store(full); err == nil {
		t.Fatal("prefix / accepted")
	}
	full.Prefix = "mcp-uploads"
	st, err := NewS3Store(full)
	if err != nil {
		t.Fatal(err)
	}
	if st.prefix != "mcp-uploads/" {
		t.Fatalf("prefix %q, want a trailing slash", st.prefix)
	}
}

// markerVariants runs a test with store-backed and Redis-backed markers.
func markerVariants(t *testing.T) map[string]func(*Service) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return map[string]func(*Service){
		"store": func(*Service) {},
		"redis": func(s *Service) { s.Markers = RedisMarkers{RDB: rdb, Prefix: "t:" + newID() + ":"} },
	}
}

func TestUploadClaim(t *testing.T) {
	variants := markerVariants(t)
	for name, store := range stores(t) {
		for mname, setup := range variants {
			t.Run(name+"/"+mname, func(t *testing.T) {
				s, _ := newService(t, store)
				setup(s)
				ctx := context.Background()
				up := s.NewUpload("user:1")
				if code := put(t, up.UploadURL, `{"log":{}}`); code != http.StatusCreated {
					t.Fatalf("put: %d", code)
				}

				// Concurrent claims: exactly one wins.
				var wins, inUse atomic.Int32
				var winner atomic.Value
				var wg sync.WaitGroup
				for i := 0; i < 8; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						switch _, claim, err := s.Claim(ctx, up.UploadID, "user:1"); {
						case err == nil:
							wins.Add(1)
							winner.Store(claim)
						case errors.Is(err, ErrUploadInUse):
							inUse.Add(1)
						default:
							t.Errorf("claim: %v", err)
						}
					}()
				}
				wg.Wait()
				if wins.Load() != 1 || inUse.Load() != 7 {
					t.Fatalf("wins=%d inUse=%d", wins.Load(), inUse.Load())
				}

				// Releasing with a wrong token keeps the claim.
				s.Release(ctx, up.UploadID, "other")
				if _, _, err := s.Claim(ctx, up.UploadID, "user:1"); !errors.Is(err, ErrUploadInUse) {
					t.Fatalf("claim after foreign release: %v", err)
				}
				// A failed hand-off releases the claim; the upload stays usable.
				s.Release(ctx, " "+up.UploadID+" ", winner.Load().(string))
				_, claim, err := s.Claim(ctx, " "+up.UploadID, "user:1")
				if err != nil {
					t.Fatalf("claim after release: %v", err)
				}
				// Peeking does not use the upload up.
				if _, err := s.Take(ctx, up.UploadID, "user:1"); err != nil {
					t.Fatalf("take while claimed: %v", err)
				}

				s.Consume(ctx, up.UploadID+" ", claim)
				if _, _, err := s.Claim(ctx, up.UploadID, "user:1"); !errors.Is(err, ErrUnknownUpload) {
					t.Fatalf("claim after consume: %v", err)
				}
				// The link cannot be replayed after the upload was used.
				if code := put(t, up.UploadURL, `{"log":{}}`); code != http.StatusConflict {
					t.Fatalf("replayed put: %d", code)
				}
			})
		}
	}
}

func TestStaleClaimIsTakenOver(t *testing.T) {
	s, _ := newService(t, NewMemoryStore())
	now := time.Now()
	s.now = func() time.Time { return now }
	s.ClaimTTL = time.Minute
	ctx := context.Background()
	up := s.NewUpload("user:1")
	if code := put(t, up.UploadURL, `{"log":{}}`); code != http.StatusCreated {
		t.Fatalf("put: %d", code)
	}
	if _, _, err := s.Claim(ctx, up.UploadID, "user:1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Claim(ctx, up.UploadID, "user:1"); !errors.Is(err, ErrUploadInUse) {
		t.Fatalf("fresh claim: %v", err)
	}
	now = now.Add(2 * time.Minute) // the first call died
	if _, _, err := s.Claim(ctx, up.UploadID, "user:1"); err != nil {
		t.Fatalf("stale claim not taken over: %v", err)
	}
}

// failingMarkers refuses to write the used marker.
type failingMarkers struct{ StoreMarkers }

func (m failingMarkers) Create(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if strings.HasSuffix(key, ".used") {
		return errors.New("marker store down")
	}
	return m.StoreMarkers.Create(ctx, key, value, ttl)
}

func TestConsumeFailsClosed(t *testing.T) {
	store := NewMemoryStore()
	s, _ := newService(t, store)
	s.Markers = failingMarkers{StoreMarkers{Store: store}}
	ctx := context.Background()
	up := s.NewUpload("user:1")
	if code := put(t, up.UploadURL, `{"log":{}}`); code != http.StatusCreated {
		t.Fatalf("put: %d", code)
	}
	_, claim, err := s.Claim(ctx, up.UploadID, "user:1")
	if err != nil {
		t.Fatal(err)
	}
	s.Consume(ctx, up.UploadID, claim)
	// The claim stays, so the link cannot be replayed.
	if code := put(t, up.UploadURL, `{"log":{}}`); code != http.StatusConflict {
		t.Fatalf("replayed put after marker failure: %d", code)
	}
	if _, _, err := s.Claim(ctx, up.UploadID, "user:1"); err == nil {
		t.Fatal("upload reusable after marker failure")
	}
}

func TestFileStoreSweepStaysInItsDirectories(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(other, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Sweep(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("sweep removed a foreign file: %v", err)
	}
}

// failingRedisMarkers refuses to write the used marker in Redis.
type failingRedisMarkers struct{ RedisMarkers }

func (m failingRedisMarkers) Create(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if strings.HasSuffix(key, ".used") {
		return errors.New("redis down")
	}
	return m.RedisMarkers.Create(ctx, key, value, ttl)
}

func TestConsumeFailsClosedWithRedis(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	s, _ := newService(t, NewMemoryStore())
	s.Markers = failingRedisMarkers{RedisMarkers{RDB: rdb, Prefix: "t:"}}
	s.ClaimTTL = time.Minute
	s.UsedTTL = 24 * time.Hour
	ctx := context.Background()
	up := s.NewUpload("user:1")
	if code := put(t, up.UploadURL, `{"log":{}}`); code != http.StatusCreated {
		t.Fatalf("put: %d", code)
	}
	id := strings.TrimPrefix(up.UploadID, "upl_")
	_, claim, err := s.Claim(ctx, up.UploadID, "user:1")
	if err != nil {
		t.Fatal(err)
	}
	s.Consume(ctx, up.UploadID, claim)
	if ttl := mr.TTL("t:" + claimKey(id)); ttl < time.Hour {
		t.Fatalf("claim TTL not extended: %s", ttl)
	}
	// Even once the claim is gone, the store fallback marker blocks a replay.
	mr.Del("t:" + claimKey(id))
	if code := put(t, up.UploadURL, `{"log":{}}`); code != http.StatusConflict {
		t.Fatalf("replayed put: %d", code)
	}
}

func TestStoreTakeoverRequiresOwnClaim(t *testing.T) {
	store := NewMemoryStore()
	m := StoreMarkers{Store: store}
	// Simulate a racing caller: after our create, the claim holds their token.
	racing := &racingMarkers{StoreMarkers: m}
	s, _ := newService(t, store)
	s.Markers = racing
	now := time.Now()
	s.now = func() time.Time { return now }
	s.ClaimTTL = time.Minute
	ctx := context.Background()
	up := s.NewUpload("user:1")
	if code := put(t, up.UploadURL, `{"log":{}}`); code != http.StatusCreated {
		t.Fatalf("put: %d", code)
	}
	if _, _, err := s.Claim(ctx, up.UploadID, "user:1"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	racing.steal = true
	if _, _, err := s.Claim(ctx, up.UploadID, "user:1"); !errors.Is(err, ErrUploadInUse) {
		t.Fatalf("takeover that lost the race: %v", err)
	}
}

// racingMarkers replaces a freshly created claim with another caller's.
type racingMarkers struct {
	StoreMarkers
	steal bool
}

func (m *racingMarkers) Create(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := m.StoreMarkers.Create(ctx, key, value, ttl); err != nil {
		return err
	}
	if m.steal && strings.HasSuffix(key, ".claim") {
		_ = m.Store.Delete(ctx, key)
		return m.StoreMarkers.Create(ctx, key, []byte("1.other"), ttl)
	}
	return nil
}
