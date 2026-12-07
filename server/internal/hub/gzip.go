package hub

import (
	"cmp"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/webasset"
)

// Skip secret-bearing admin pages, cookies, ranges and streams when negotiating compression.
const gzipMinSize = webasset.MinSize

// Saving bytes matters more than CPU time on slow links. Level 6 cut measured
// JSON response sizes by 13–17% compared with level 1.
var gzipWriters = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
	return w
}}

// gzipResponses aborts a truncated compressed response before a valid gzip trailer can hide the loss.
func gzipResponses(logf func(format string, args ...any), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !gzipWanted(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w, declared: -1}
		next.ServeHTTP(gw, r)
		// close is not deferred: after a panic, net/http drops the response and nothing more should be written.
		if !gw.close() {
			// The request log has already counted this as a success; say that the client got a broken response.
			if gw.err != nil {
				logf("[%s] %s %s: aborted a gzipped response: %v", w.Header().Get("X-Request-Id"), r.Method, loggedPath(r.URL.Path), gw.err)
			} else {
				logf("[%s] %s %s: aborted a gzipped response after %d of %d declared bytes",
					w.Header().Get("X-Request-Id"), r.Method, loggedPath(r.URL.Path), gw.written, gw.declared)
			}
			panic(http.ErrAbortHandler)
		}
	})
}

// gzipWanted: the client takes gzip, and the request is one whose answer may be compressed.
func gzipWanted(r *http.Request) bool {
	return encodable(r) && acceptsGzip(r.Header.Values("Accept-Encoding"))
}

// brotliWanted negotiates stored web assets only.
func brotliWanted(r *http.Request) bool {
	return encodable(r) && acceptsCoding(r.Header.Values("Accept-Encoding"), "br")
}

// encodable: a request whose answer may be sent compressed at all.
func encodable(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case r.Method == http.MethodHead, r.Method == http.MethodConnect,
		r.Header.Get("Range") != "", r.Header.Get("Upgrade") != "", longLived(r),
		p == "/admin", strings.HasPrefix(p, "/admin/"), strings.HasPrefix(p, "/api/v1/admin/"):
		return false
	}
	return true
}

// acceptsGzip reads Accept-Encoding: gzip, or *, with a q above 0.
func acceptsGzip(values []string) bool {
	return acceptsCoding(values, "gzip")
}

// acceptsCoding honors the first matching coding over any wildcard.
func acceptsCoding(values []string, coding string) bool {
	starred := false
	for _, value := range values {
		for part := range strings.SplitSeq(value, ",") {
			name, params, _ := strings.Cut(part, ";")
			name = strings.TrimSpace(name)
			star := coding == "gzip" && name == "*"
			if !star && !strings.EqualFold(name, coding) && !(coding == "gzip" && strings.EqualFold(name, "x-gzip")) {
				continue
			}
			quality := 1.0
			for param := range strings.SplitSeq(params, ";") {
				k, v, ok := strings.Cut(param, "=")
				if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
					if q, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
						quality = q
					}
				}
			}
			if !star {
				return quality > 0
			}
			starred = quality > 0
		}
	}
	return starred
}

// gzipWriter buffers only until type, size or a flush determines the representation.
type gzipWriter struct {
	http.ResponseWriter
	status  int    // the status the handler gave, held until the decision
	buf     []byte // the first bytes, held until the decision
	decided bool
	gz      *gzip.Writer // nil: not compressing
	// Compare original length with uncompressed writes before emitting the gzip trailer.
	declared int64
	written  int64
	err      error
}

func (g *gzipWriter) WriteHeader(code int) {
	if g.decided || code < 200 { // an informational answer (103) goes at once; the real one comes later
		g.ResponseWriter.WriteHeader(code)
		return
	}
	if g.status == 0 {
		g.status = code
	}
}

func (g *gzipWriter) Write(p []byte) (int, error) {
	if !g.decided {
		g.status = cmp.Or(g.status, http.StatusOK)
		// Only the sniff prefix may need joining across writes. Never retain the caller's slice.
		sample := p
		if len(g.buf) != 0 {
			sample = g.buf
			if len(sample) < 512 && g.Header().Get("Content-Type") == "" {
				var prefix [512]byte
				n := copy(prefix[:], g.buf)
				n += copy(prefix[n:], p)
				sample = prefix[:n]
			}
		}
		compress := g.compressible(sample)
		if compress && len(g.buf)+len(p) < gzipMinSize {
			g.buf = append(g.buf, p...)
			return len(p), nil
		}
		if err := g.start(compress, sample); err != nil {
			return 0, err
		}
	}
	return g.write(p)
}

func (g *gzipWriter) write(p []byte) (int, error) {
	var dst io.Writer = g.ResponseWriter
	if g.gz != nil {
		dst = g.gz
	}
	n, err := dst.Write(p)
	g.written += int64(n)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	if g.err == nil {
		g.err = err
	}
	return n, err
}

// Flush sends what is held, compressed when it may be, and then whatever gzip has; a stream goes out as it comes.
func (g *gzipWriter) Flush() {
	if !g.decided {
		g.status = cmp.Or(g.status, http.StatusOK)
		_ = g.start(g.compressible(g.buf), g.buf)
	}
	if g.gz != nil {
		g.err = cmp.Or(g.err, g.gz.Flush())
	}
	if err := http.NewResponseController(g.ResponseWriter).Flush(); g.gz != nil && !errors.Is(err, http.ErrNotSupported) {
		g.err = cmp.Or(g.err, err)
	}
}

// Unwrap lets http.ResponseController reach the connection beneath: deadlines, and a hijack before anything was written.
func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// compressible: what the response says of itself, and its first bytes, allow compressing it.
func (g *gzipWriter) compressible(sample []byte) bool {
	h := g.Header()
	switch {
	case g.status < 200, g.status == http.StatusNoContent, g.status == http.StatusNotModified,
		g.status == http.StatusPartialContent, h.Get("Content-Encoding") != "", h.Get("Content-Range") != "",
		len(h.Values("Set-Cookie")) > 0:
		return false
	}
	if n, err := strconv.Atoi(h.Get("Content-Length")); err == nil && n < gzipMinSize {
		return false
	}
	ct := h.Get("Content-Type")
	if ct == "" {
		if len(sample) == 0 {
			return false // nothing to tell the type by
		}
		ct = http.DetectContentType(sample)
	}
	return webasset.CompressibleType(ct)
}

// start sends the header, compressed or as it is, and then what was held.
func (g *gzipWriter) start(compress bool, sample []byte) error {
	g.decided = true
	if compress {
		h := g.Header()
		if h.Get("Content-Type") == "" { // net/http would sniff the compressed bytes
			h.Set("Content-Type", http.DetectContentType(sample))
		}
		if n, err := strconv.ParseInt(h.Get("Content-Length"), 10, 64); err == nil && n >= 0 {
			g.declared = n
		}
		h.Del("Content-Length")
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
		if etag := h.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
			h.Set("ETag", "W/"+etag) // another representation of the same content
		}
		g.gz = gzipWriters.Get().(*gzip.Writer)
		g.gz.Reset(g.ResponseWriter)
	}
	g.ResponseWriter.WriteHeader(g.status)
	buf := g.buf
	g.buf = nil
	if len(buf) == 0 {
		return nil
	}
	_, err := g.write(buf)
	return err
}

// close finishes complete compressed bodies and returns false on a failed or truncated write.
func (g *gzipWriter) close() bool {
	if !g.decided && (g.status != 0 || len(g.buf) > 0) {
		_ = g.start(false, nil)
	}
	if g.gz == nil {
		return true
	}
	complete := g.declared < 0 || g.written == g.declared
	if complete && g.err == nil {
		g.err = g.gz.Close()
	}
	g.gz.Reset(io.Discard)
	gzipWriters.Put(g.gz)
	g.gz = nil
	return complete && g.err == nil
}
