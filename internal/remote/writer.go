package remote

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"mocklet-mcp/internal/principal"
)

// responseWriter records status and size for the access log and, on
// streamed (SSE) responses, writes ": ping" comments while the handler is
// silent so proxies (Cloudflare drops idle responses after 125 s) keep the
// stream open.
type responseWriter struct {
	w http.ResponseWriter

	mu          sync.Mutex
	status      int
	bytes       int64
	wroteHeader bool
	// atBoundary is true when the body so far ends between SSE events.
	atBoundary bool
	tail       [2]byte

	keepAlive time.Duration
	stop      chan struct{}
	stopped   chan struct{}
	principal *principal.Principal
}

func newResponseWriter(w http.ResponseWriter) *responseWriter {
	return &responseWriter{w: w, status: http.StatusOK, atBoundary: true}
}

func (rw *responseWriter) Header() http.Header { return rw.w.Header() }

func (rw *responseWriter) WriteHeader(code int) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	rw.writeHeaderLocked(code)
}

func (rw *responseWriter) writeHeaderLocked(code int) {
	if rw.wroteHeader {
		return
	}
	rw.wroteHeader = true
	rw.status = code
	rw.w.WriteHeader(code)
	if rw.keepAlive > 0 && code == http.StatusOK && strings.HasPrefix(rw.w.Header().Get("Content-Type"), "text/event-stream") {
		rw.startPingerLocked()
	}
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if !rw.wroteHeader {
		rw.writeHeaderLocked(http.StatusOK)
	}
	n, err := rw.w.Write(b)
	rw.bytes += int64(n)
	if n > 0 {
		written := b[:n]
		if len(written) >= 2 {
			copy(rw.tail[:], written[len(written)-2:])
		} else {
			rw.tail[0], rw.tail[1] = rw.tail[1], written[0]
		}
		rw.atBoundary = rw.tail == [2]byte{'\n', '\n'}
	}
	return n, err
}

func (rw *responseWriter) Flush() {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if f, ok := rw.w.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack is not supported for MCP but kept for completeness.
func (rw *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := rw.w.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("hijack not supported")
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (rw *responseWriter) Unwrap() http.ResponseWriter { return rw.w }

func (rw *responseWriter) enableKeepAlive(interval time.Duration) {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	rw.keepAlive = interval
}

func (rw *responseWriter) startPingerLocked() {
	if rw.stop != nil {
		return
	}
	stop, stopped, interval := make(chan struct{}), make(chan struct{}), rw.keepAlive
	rw.stop, rw.stopped = stop, stopped
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				rw.mu.Lock()
				if rw.atBoundary {
					if _, err := rw.w.Write([]byte(": ping\n\n")); err == nil {
						if f, ok := rw.w.(http.Flusher); ok {
							f.Flush()
						}
					}
				}
				rw.mu.Unlock()
			}
		}
	}()
}

// stopKeepAlive stops the pinger before the handler returns.
func (rw *responseWriter) stopKeepAlive() {
	rw.mu.Lock()
	stop, stopped := rw.stop, rw.stopped
	rw.stop = nil
	rw.mu.Unlock()
	if stop != nil {
		close(stop)
		<-stopped
	}
}
