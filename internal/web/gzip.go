package web

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// gzipMinSize is the minimum JSON payload size (1 KiB) required before enabling gzip.
const gzipMinSize = 1024

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

var gzipRWPool = sync.Pool{
	New: func() any {
		return &gzipResponseWriter{}
	},
}

// withGzipJSON wraps an http.Handler to gzip-compress JSON /api/* responses
// of at least gzipMinSize bytes when the client sends Accept-Encoding: gzip.
// Non-JSON responses (SSE, binary streams, images) and 304/204 responses pass through untouched.
func withGzipJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") ||
			r.Method == http.MethodHead ||
			!acceptsGzip(r.Header.Get("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		gw := gzipRWPool.Get().(*gzipResponseWriter)
		gw.reset(w)
		defer func() {
			gw.close()
			gw.ResponseWriter = nil
			gzipRWPool.Put(gw)
		}()
		next.ServeHTTP(gw, r)
	})
}

type gzipResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	passthrough bool
	gz          *gzip.Writer
	buf         [gzipMinSize]byte
	bufLen      int
}

func (g *gzipResponseWriter) reset(w http.ResponseWriter) {
	g.ResponseWriter = w
	g.status = http.StatusOK
	g.wroteHeader = false
	g.passthrough = false
	g.gz = nil
	g.bufLen = 0
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.status = code
	g.wroteHeader = true

	if code < 200 || code == http.StatusNoContent || code == http.StatusNotModified ||
		g.Header().Get("Content-Encoding") != "" ||
		!isJSONContentType(g.Header().Get("Content-Type")) {
		g.passthrough = true
		g.ResponseWriter.WriteHeader(code)
	}
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	if g.passthrough {
		return g.ResponseWriter.Write(p)
	}
	if g.gz != nil {
		return g.gz.Write(p)
	}
	if g.bufLen+len(p) < gzipMinSize {
		copy(g.buf[g.bufLen:], p)
		g.bufLen += len(p)
		return len(p), nil
	}

	h := g.ResponseWriter.Header()
	appendVary(h, "Accept-Encoding")
	h.Set("Content-Encoding", "gzip")
	h.Del("Content-Length")
	g.ResponseWriter.WriteHeader(g.status)

	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(g.ResponseWriter)
	g.gz = gz

	if g.bufLen > 0 {
		if _, err := gz.Write(g.buf[:g.bufLen]); err != nil {
			return 0, err
		}
		g.bufLen = 0
	}
	return gz.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	if g.passthrough {
		if f, ok := g.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	if g.gz != nil {
		_ = g.gz.Flush()
		if f, ok := g.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	if g.wroteHeader {
		g.flushUncompressed()
		if f, ok := g.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
	}
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func (g *gzipResponseWriter) flushUncompressed() {
	g.passthrough = true
	appendVary(g.ResponseWriter.Header(), "Accept-Encoding")
	g.ResponseWriter.WriteHeader(g.status)
	if g.bufLen > 0 {
		_, _ = g.ResponseWriter.Write(g.buf[:g.bufLen])
		g.bufLen = 0
	}
}

func (g *gzipResponseWriter) close() {
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
		return
	}
	if !g.passthrough && g.wroteHeader {
		g.flushUncompressed()
	}
}

func isJSONContentType(ct string) bool {
	ct = strings.TrimSpace(ct)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	return strings.EqualFold(ct, "application/json")
}

func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	for part := range strings.SplitSeq(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		enc, params, hasParams := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		if !hasParams {
			return true
		}
		q := 1.0
		for param := range strings.SplitSeq(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = parsed
				}
			}
		}
		return q > 0
	}
	return false
}

func appendVary(h http.Header, token string) {
	for _, existing := range h.Values("Vary") {
		for part := range strings.SplitSeq(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return
			}
		}
	}
	h.Add("Vary", token)
}
