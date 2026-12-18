package uploads

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Defaults of the plan (§5.1).
const (
	DefaultLinkTTL       = 15 * time.Minute
	DefaultSweepInterval = 15 * time.Minute
	uploadIDPrefix       = "upl_"
	downloadIDPrefix     = "dl_"
)

var idRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Errors of Take.
var (
	ErrUnknownUpload = errors.New("unknown, expired or already used upload_id")
	ErrUploadInUse   = errors.New("upload_id is being used by another call")
	ErrTooLarge      = errors.New("HAR is larger than the limit")
)

// Service issues signed upload and download links and serves them.
type Service struct {
	Store Store
	// Key signs links and owner tags.
	Key []byte
	// BaseURL is the public origin, e.g. https://mcp.mocklet.io.
	BaseURL  string
	MaxBytes int64
	LinkTTL  time.Duration
	// Allow limits uploads per owner tag (10 per minute in the plan).
	Allow func(ctx context.Context, key string) (bool, time.Duration)
	// Observe records an upload attempt for metrics.
	Observe func(source, result string, bytes int)
	Logger  *slog.Logger

	now func() time.Time
}

// Upload is a signed upload link.
type Upload struct {
	UploadID  string    `json:"upload_id"`
	UploadURL string    `json:"upload_url"`
	Method    string    `json:"method"`
	MaxBytes  int64     `json:"max_bytes"`
	ExpiresAt time.Time `json:"expires_at"`
	Command   string    `json:"command"`
}

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Service) ttl() time.Duration {
	if s.LinkTTL > 0 {
		return s.LinkTTL
	}
	return DefaultLinkTTL
}

func (s *Service) observe(source, result string, n int) {
	if s.Observe != nil {
		s.Observe(source, result, n)
	}
}

// OwnerTag returns the opaque tag that binds objects to a principal key.
func (s *Service) OwnerTag(principalKey string) string {
	return base64.RawURLEncoding.EncodeToString(s.mac("owner", principalKey)[:12])
}

func (s *Service) mac(parts ...string) []byte {
	h := hmac.New(sha256.New, s.Key)
	for _, p := range parts {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
	}
	return h.Sum(nil)
}

func (s *Service) sign(method, id string, exp int64, owner string) string {
	return base64.RawURLEncoding.EncodeToString(s.mac(method, id, strconv.FormatInt(exp, 10), owner))
}

func (s *Service) verify(r *http.Request, method, id string) (owner string, ok bool) {
	q := r.URL.Query()
	exp, err := strconv.ParseInt(q.Get("exp"), 10, 64)
	if err != nil || s.clock().Unix() > exp {
		return "", false
	}
	owner = q.Get("o")
	want := s.sign(method, id, exp, owner)
	return owner, hmac.Equal([]byte(want), []byte(q.Get("sig")))
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewUpload returns a signed single-use upload link for principalKey.
func (s *Service) NewUpload(principalKey string) Upload {
	id := newID()
	owner := s.OwnerTag(principalKey)
	exp := s.clock().Add(s.ttl()).Truncate(time.Second)
	url := fmt.Sprintf("%s/uploads/%s?exp=%d&o=%s&sig=%s", s.BaseURL, id, exp.Unix(), owner, s.sign(http.MethodPut, id, exp.Unix(), owner))
	return Upload{
		UploadID:  uploadIDPrefix + id,
		UploadURL: url,
		Method:    http.MethodPut,
		MaxBytes:  s.MaxBytes,
		ExpiresAt: exp.UTC(),
		Command:   fmt.Sprintf("curl -sS -T ./file.har %q", url),
	}
}

// HandlePut serves PUT /uploads/{id}.
func (s *Service) HandlePut(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	owner, ok := s.verify(r, http.MethodPut, id)
	if !idRe.MatchString(id) || !ok {
		s.observe("upload_url", "bad_signature", 0)
		writeError(w, http.StatusForbidden, "invalid_signature", "The upload link is invalid or expired. Create a new one with mocklet_create_upload_url.")
		return
	}
	if s.Allow != nil {
		if allowed, wait := s.Allow(r.Context(), "upload:"+owner); !allowed {
			s.observe("upload_url", "rate_limited", 0)
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many uploads. Try again in a minute.")
			return
		}
	}
	if r.ContentLength > s.MaxBytes {
		s.observe("upload_url", "too_large", 0)
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("The HAR is larger than %d bytes.", s.MaxBytes))
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.MaxBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.observe("upload_url", "too_large", 0)
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("The HAR is larger than %d bytes.", s.MaxBytes))
			return
		}
		writeError(w, http.StatusBadRequest, "read_failed", "Could not read the request body.")
		return
	}
	if len(data) == 0 || !json.Valid(data) {
		s.observe("upload_url", "invalid", len(data))
		writeError(w, http.StatusBadRequest, "invalid_har", "The body is not a JSON HAR document.")
		return
	}
	// A used (or claimed) upload leaves a marker until the sweeper removes
	// it, after the link expired: a link cannot be replayed after its upload
	// was imported.
	for _, marker := range []string{usedKey(id), claimKey(id)} {
		_, _, err := s.Store.Get(r.Context(), marker)
		if err == nil {
			s.observe("upload_url", "reused", 0)
			writeError(w, http.StatusConflict, "already_used", "This upload link was already used. Create a new one.")
			return
		}
		if !errors.Is(err, ErrNotFound) {
			s.Logger.Error("upload store failed", "error", err)
			writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "Could not store the upload. Try again.")
			return
		}
	}
	sum := sha256.Sum256(data)
	meta := Meta{Owner: owner, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	switch err := s.Store.Create(r.Context(), harKey(id), data, meta); {
	case errors.Is(err, ErrExists):
		s.observe("upload_url", "reused", 0)
		writeError(w, http.StatusConflict, "already_used", "This upload link was already used. Create a new one.")
		return
	case err != nil:
		s.Logger.Error("upload store failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "Could not store the upload. Try again.")
		return
	}
	s.observe("upload_url", "ok", len(data))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"upload_id": uploadIDPrefix + id, "size": meta.Size, "sha256": meta.SHA256})
}

func harKey(id string) string   { return "u/" + id + ".har" }
func claimKey(id string) string { return "u/" + id + ".claim" }
func usedKey(id string) string  { return "u/" + id + ".used" }

// Take returns the HAR of an upload owned by principalKey without using it
// up (read-only tools such as validation).
func (s *Service) Take(ctx context.Context, uploadID, principalKey string) ([]byte, error) {
	id, ok := trimID(strings.TrimSpace(uploadID), uploadIDPrefix)
	if !ok {
		return nil, ErrUnknownUpload
	}
	data, meta, err := s.Store.Get(ctx, harKey(id))
	if errors.Is(err, ErrNotFound) {
		return nil, ErrUnknownUpload
	}
	if err != nil {
		return nil, err
	}
	if !hmac.Equal([]byte(meta.Owner), []byte(s.OwnerTag(principalKey))) {
		return nil, ErrUnknownUpload
	}
	if int64(len(data)) > s.MaxBytes {
		return nil, ErrTooLarge
	}
	return data, nil
}

// Claim reserves an upload for one tool call and returns its HAR. Exactly
// one concurrent caller wins; the others get ErrUploadInUse. Call Consume
// after the Mocklet API accepted the HAR, Release otherwise.
func (s *Service) Claim(ctx context.Context, uploadID, principalKey string) ([]byte, error) {
	data, err := s.Take(ctx, uploadID, principalKey)
	if err != nil {
		return nil, err
	}
	id, _ := trimID(strings.TrimSpace(uploadID), uploadIDPrefix)
	switch err := s.Store.Create(ctx, claimKey(id), []byte("claim"), Meta{Owner: s.OwnerTag(principalKey)}); {
	case errors.Is(err, ErrExists):
		return nil, ErrUploadInUse
	case err != nil:
		return nil, err
	}
	// The upload may have been consumed between Take and the claim.
	if _, _, err := s.Store.Get(ctx, harKey(id)); err != nil {
		s.Release(ctx, uploadID)
		if errors.Is(err, ErrNotFound) {
			return nil, ErrUnknownUpload
		}
		return nil, err
	}
	return data, nil
}

// Release gives a claimed upload back after a failed hand-off.
func (s *Service) Release(ctx context.Context, uploadID string) {
	id, ok := trimID(strings.TrimSpace(uploadID), uploadIDPrefix)
	if !ok {
		return
	}
	if err := s.Store.Delete(context.WithoutCancel(ctx), claimKey(id)); err != nil {
		s.Logger.Warn("upload release failed", "error", err)
	}
}

// Consume uses up a claimed upload after a successful hand-off: it leaves
// a "used" marker (so the link cannot be replayed) and deletes the HAR.
func (s *Service) Consume(ctx context.Context, uploadID string) {
	id, ok := trimID(strings.TrimSpace(uploadID), uploadIDPrefix)
	if !ok {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if err := s.Store.Create(ctx, usedKey(id), []byte("used"), Meta{}); err != nil && !errors.Is(err, ErrExists) {
		s.Logger.Warn("upload marker failed", "error", err)
	}
	if err := s.Store.Delete(ctx, harKey(id)); err != nil {
		s.Logger.Warn("upload delete failed", "error", err)
	}
	if err := s.Store.Delete(ctx, claimKey(id)); err != nil {
		s.Logger.Warn("upload claim delete failed", "error", err)
	}
}

// NewDownload stores data and returns a signed download link.
func (s *Service) NewDownload(ctx context.Context, data []byte, principalKey string) (string, time.Time, error) {
	id := newID()
	owner := s.OwnerTag(principalKey)
	sum := sha256.Sum256(data)
	if err := s.Store.Create(ctx, "d/"+id+".har", data, Meta{Owner: owner, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}); err != nil {
		return "", time.Time{}, err
	}
	exp := s.clock().Add(s.ttl()).Truncate(time.Second)
	url := fmt.Sprintf("%s/downloads/%s?exp=%d&o=%s&sig=%s", s.BaseURL, id, exp.Unix(), owner, s.sign(http.MethodGet, id, exp.Unix(), owner))
	return url, exp.UTC(), nil
}

// HandleGet serves GET /downloads/{id}.
func (s *Service) HandleGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.verify(r, http.MethodGet, id); !idRe.MatchString(id) || !ok {
		writeError(w, http.StatusForbidden, "invalid_signature", "The download link is invalid or expired.")
		return
	}
	data, _, err := s.Store.Get(r.Context(), "d/"+id+".har")
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "The download has expired.")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "Could not read the download. Try again.")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="template.har"`)
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = w.Write(data)
}

// RunSweeper deletes objects older than ttl every interval until ctx ends.
// Every replica may run it: deletes are idempotent.
func (s *Service) RunSweeper(ctx context.Context, ttl, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultSweepInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		n, err := s.Store.Sweep(ctx, s.clock().Add(-ttl))
		if err != nil && ctx.Err() == nil {
			s.Logger.Warn("upload sweep failed", "error", err)
		} else if n > 0 {
			s.Logger.Info("upload sweep", "deleted", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func trimID(id, prefix string) (string, bool) {
	if len(id) != len(prefix)+32 || id[:len(prefix)] != prefix {
		return "", false
	}
	raw := id[len(prefix):]
	return raw, idRe.MatchString(raw)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": message})
}
