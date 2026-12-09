// SPDX-License-Identifier: Apache-2.0
//
// gzip.go — response compression for the sidecar's compressible surfaces:
// the JSON RPC routes, the transport/login probes and the static SPA tree,
// never the hijacked /ws upgrade. Browser fetch advertises
// Accept-Encoding: gzip and decompresses transparently, so this changes no
// client code; long-session JSON shrinks ~5-15x on the wire. The wrapper
// buffers up to gzipMinBytes: responses finishing under it are written raw
// (framing overhead would exceed the win), larger ones stream through gzip.
// Non-200 statuses, pre-encoded upstream bodies, incompressible media types
// and gzip-incapable clients all pass through identity; an engaged 200 (the
// advert plus a compressible type) always carries Vary: Accept-Encoding,
// even when the threshold commits it raw.
// specs/domains/web-access.md (response compression).

package webaccess

import (
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const (
	// gzipMinBytes is the buffering threshold: a response that finishes
	// under it is written raw — the gzip framing (~23 bytes of header and
	// trailer per stream) can dwarf a sub-KiB payload.
	gzipMinBytes = 1 << 10 // 1 KiB
)

// gzipWriters recycle the deflate state — gzip.NewWriter would otherwise
// allocate window and tables on every compressed response. One pool at the
// library default level serves every wrapped surface (ADR-147, decision 2).
var gzipWriters = &sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

// acceptsGzip reports whether the client explicitly advertises gzip, with
// q-value parsing (q<=0 declines). The wildcard "*" is deliberately not
// accepted: browsers never send it for encodings, and this gate exists to
// mirror the advert browsers actually send.
func acceptsGzip(r *http.Request) bool {
	ae := r.Header.Get("Accept-Encoding")
	if ae == "" {
		return false
	}
	for _, part := range strings.Split(ae, ",") {
		token := part
		if i := strings.IndexByte(token, ';'); i >= 0 {
			if gzipDeclined(token[i+1:]) {
				continue
			}
			token = token[:i]
		}
		if strings.EqualFold(strings.TrimSpace(token), "gzip") {
			return true
		}
	}
	return false
}

// gzipDeclined reports whether a `;q=...` parameter list carries an explicit
// q of zero or less; unparseable parameters keep the default (q=1).
func gzipDeclined(params string) bool {
	for _, p := range strings.Split(params, ";") {
		p = strings.TrimSpace(p)
		if !strings.HasPrefix(strings.ToLower(p), "q=") {
			continue
		}
		q, err := strconv.ParseFloat(strings.TrimSpace(p[2:]), 64)
		return err == nil && q <= 0
	}
	return false
}

// compressibleContentType reports whether the media type compresses
// worthwhile: the textual families plus the JSON/XML dialects (svg, wasm-adjacent
// text). Pre-compressed formats — woff2, png, jpg, webp, ico — match nothing
// here and pass through identity.
func compressibleContentType(ct string) bool {
	media, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	media = strings.ToLower(media)
	if strings.HasPrefix(media, "text/") {
		return true
	}
	switch media {
	case "application/json", "application/xml", "application/javascript", "image/svg+xml":
		return true
	}
	return strings.HasSuffix(media, "+json") || strings.HasSuffix(media, "+xml")
}

// gzipResponseWriter is the threshold-deciding response wrapper. It moves
// through three modes: pending (buffering, undecided), passthrough (identity,
// decided at WriteHeader: non-200, upstream already encoded, incompressible
// type) and streaming (committed to gzip when the buffer crosses the
// threshold). done() commits a pending buffer raw and closes a streaming
// writer; the middleware defers it exactly once per response.
type gzipResponseWriter struct {
	http.ResponseWriter
	log *slog.Logger
	tee io.Writer // optional secondary sink for the compressed bytes (static cache)

	mode      int
	status    int
	hasStatus bool
	finished  bool
	buf       []byte
	gz        *gzip.Writer
	rawBytes  int
	err       error // first underlying write/close failure, surfaced to the cache hook
}

const (
	gzipModePending = iota
	gzipModePassthrough
	gzipModeStreaming
)

func newGzipResponseWriter(w http.ResponseWriter, log *slog.Logger, tee io.Writer) *gzipResponseWriter {
	return &gzipResponseWriter{ResponseWriter: w, log: log, tee: tee}
}

// Unwrap hands the underlying writer to http.NewResponseController so route
// middleware (armReadDeadline) still reaches the connection through the
// wrapper.
func (g *gzipResponseWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.hasStatus {
		return // superfluous — the first call wins, like net/http
	}
	g.status, g.hasStatus = code, true
	h := g.Header()
	if code != http.StatusOK || h.Get("Content-Encoding") != "" || !compressibleContentType(h.Get("Content-Type")) {
		g.mode = gzipModePassthrough
		g.ResponseWriter.WriteHeader(code)
		return
	}
	// 200 and compressible: stay pending — the threshold decides gzip vs
	// raw, but the encoding choice is already client-dependent, so the
	// response varies on the advert no matter which way it commits.
	h.Add("Vary", "Accept-Encoding")
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	switch g.mode {
	case gzipModePassthrough:
		return g.writeDirect(p)
	case gzipModeStreaming:
		return g.writeGzip(p)
	}
	if !g.hasStatus {
		g.WriteHeader(http.StatusOK)
	}
	if g.mode == gzipModePassthrough {
		return g.writeDirect(p)
	}
	// Buffer only up to the threshold: a large single Write must not be
	// copied a second time just to make the encoding decision — the tail
	// goes straight into the deflate stream once streaming starts.
	take := min(gzipMinBytes-len(g.buf), len(p))
	g.buf = append(g.buf, p[:take]...)
	g.rawBytes += take
	if len(g.buf) < gzipMinBytes {
		return take, nil
	}
	g.startStreaming()
	if take == len(p) {
		return len(p), g.err
	}
	n, err := g.writeGzip(p[take:])
	return take + n, err
}

// startStreaming commits the buffered response to gzip: headers stamped,
// deflate state drawn from the level's pool, buffer replayed into it.
func (g *gzipResponseWriter) startStreaming() {
	h := g.Header()
	h.Set("Content-Encoding", "gzip")
	h.Del("Content-Length") // the pre-gzip length is stale once the body deflates
	var dst io.Writer = g.ResponseWriter
	if g.tee != nil {
		dst = io.MultiWriter(dst, g.tee)
	}
	g.gz, _ = gzipWriters.Get().(*gzip.Writer)
	g.gz.Reset(dst)
	g.mode = gzipModeStreaming
	g.ResponseWriter.WriteHeader(g.status)
	if _, err := g.gz.Write(g.buf); err != nil && g.err == nil {
		g.err = err
	}
	g.buf = nil
	if g.log != nil {
		g.log.Debug("webaccess: gzip streaming response", "bytes_in", g.rawBytes)
	}
}

func (g *gzipResponseWriter) writeGzip(p []byte) (int, error) {
	g.rawBytes += len(p)
	if _, err := g.gz.Write(p); err != nil {
		if g.err == nil {
			g.err = err
		}
		return 0, err
	}
	return len(p), nil
}

func (g *gzipResponseWriter) writeDirect(p []byte) (int, error) {
	n, err := g.ResponseWriter.Write(p)
	if err != nil && g.err == nil {
		g.err = err
	}
	return n, err
}

// done finishes the response: a streaming writer closes (flushing the gzip
// trailer), a pending buffer commits raw with its now-known exact length.
// Idempotent — the middleware defers it, and a second call is a no-op.
func (g *gzipResponseWriter) done() {
	if g.finished {
		return
	}
	g.finished = true
	switch g.mode {
	case gzipModeStreaming:
		if err := g.gz.Close(); err != nil && g.err == nil {
			g.err = err
		}
		g.gz.Reset(io.Discard)
		gzipWriters.Put(g.gz)
		g.gz = nil
	case gzipModePassthrough:
		// the underlying writer owned the bytes all along
	default:
		h := g.Header()
		if h.Get("Content-Length") == "" {
			h.Set("Content-Length", strconv.Itoa(len(g.buf)))
		}
		if !g.hasStatus {
			g.status, g.hasStatus = http.StatusOK, true
		}
		g.ResponseWriter.WriteHeader(g.status)
		if _, err := g.ResponseWriter.Write(g.buf); err != nil && g.err == nil {
			g.err = err
		}
	}
}

// Flush forwards flushes: streaming flushes the deflate state first,
// passthrough reaches the underlying flusher. A pending response holds its
// bytes until done() — no route on this sidecar streams, so an early flush
// would only leak headers that the threshold decision may still amend.
func (g *gzipResponseWriter) Flush() {
	if g.mode == gzipModeStreaming && g.gz != nil {
		if err := g.gz.Flush(); err != nil && g.err == nil {
			g.err = err
		}
	}
	if g.mode == gzipModePassthrough {
		if fc, ok := g.ResponseWriter.(http.Flusher); ok {
			fc.Flush()
		}
	}
}

// gzipHandlerFunc wraps one JSON route with the gzip response writer.
// Requests without a gzip advert skip the wrapper entirely — the identity
// path keeps its pre-gzip behavior byte-for-byte.
func gzipHandlerFunc(log *slog.Logger, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r) {
			next(w, r)
			return
		}
		gw := newGzipResponseWriter(w, log, nil)
		defer gw.done()
		next(gw, r)
	}
}

// staticGzip serves the SPA tree with per-path gzip caching: the embedded
// asset tree is immutable within a run, so each compressible path deflates
// exactly once and later hits replay the cached bytes. The cache is keyed by
// request path and bounded by the tree itself — unknown paths 404 through
// the origin and are never stored; a concurrent first miss compresses twice
// and LoadOrStore keeps the winner.
type staticGzip struct {
	next  http.Handler
	cache sync.Map // path → staticGzipEntry
	log   *slog.Logger
}

type staticGzipEntry struct {
	body        []byte
	contentType string
}

func newStaticGzip(next http.Handler, log *slog.Logger) *staticGzip {
	return &staticGzip{next: next, log: log}
}

func (m *staticGzip) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Only a GET/HEAD that advertises gzip and carries no Range can hit the
	// cache; other methods, encodings and 206 slices walk the origin
	// untouched. Conditional requests are NOT diverted: a conditional GET
	// with a gzip advert hits the cache, and serveCached cannot evaluate
	// validators — it always answers 200 with the full body, never a 304
	// (the embedded tree carries no ETag/Last-Modified, so browsers send no
	// conditionals against it).
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
		!acceptsGzip(r) || r.Header.Get("Range") != "" {
		m.next.ServeHTTP(w, r)
		return
	}
	if v, ok := m.cache.Load(r.URL.Path); ok {
		e, _ := v.(staticGzipEntry)
		m.serveCached(w, r, e)
		return
	}
	// A cold HEAD cannot cross the buffering threshold on its own:
	// http.FileServer skips the body for HEAD, so the wrapper would answer
	// identity while the very next GET serves gzip — violating RFC 9110
	// §9.3.2 (HEAD SHOULD carry the headers its GET would) and the cached
	// replay promise. Populate the cache exactly as a GET would — replayed
	// into a discarding writer so no body reaches the connection — then
	// answer from the cache like any warm HEAD, one path for warm and cold.
	if r.Method == http.MethodHead {
		get := r.Clone(r.Context())
		get.Method = http.MethodGet
		rec := newDiscardWriter()
		m.serveOrigin(rec, get)
		if v, ok := m.cache.Load(r.URL.Path); ok {
			e, _ := v.(staticGzipEntry)
			m.serveCached(w, r, e)
			return
		}
		// Nothing cached (incompressible or sub-threshold asset): the
		// identity HEAD the origin serves is exactly what the GET would
		// report — fall through to it unchanged.
		m.next.ServeHTTP(w, r)
		return
	}
	m.serveOrigin(w, r)
}

// serveOrigin walks the origin tree through the gzip wrapper and stores the
// compressed bytes in the per-path cache when the response streamed.
func (m *staticGzip) serveOrigin(w http.ResponseWriter, r *http.Request) {
	tee := &bytes.Buffer{}
	gw := newGzipResponseWriter(w, m.log, tee)
	defer func() {
		gw.done()
		if gw.mode == gzipModeStreaming && gw.err == nil {
			if _, loaded := m.cache.LoadOrStore(r.URL.Path, staticGzipEntry{
				body:        tee.Bytes(),
				contentType: w.Header().Get("Content-Type"),
			}); !loaded && m.log != nil {
				m.log.Debug("webaccess: static asset cached as gzip",
					"path", r.URL.Path, "bytes_in", gw.rawBytes, "bytes_out", tee.Len())
			}
		}
	}()
	m.next.ServeHTTP(gw, r)
}

// discardWriter is a ResponseWriter that collects headers and throws body
// bytes away — the cold-HEAD cache populate replays the GET path through
// one so the compressed body is compressed once for the cache and never
// written to the client connection.
type discardWriter struct {
	h http.Header
}

func newDiscardWriter() *discardWriter { return &discardWriter{h: make(http.Header)} }

func (d *discardWriter) Header() http.Header { return d.h }

func (d *discardWriter) Write(p []byte) (int, error) { return len(p), nil }

func (d *discardWriter) WriteHeader(int) {}

// serveCached replays a stored entry: identity headers from the first
// response plus the encoding stamps.
func (m *staticGzip) serveCached(w http.ResponseWriter, r *http.Request, e staticGzipEntry) {
	h := w.Header()
	h.Set("Content-Type", e.contentType)
	h.Set("Content-Encoding", "gzip")
	h.Add("Vary", "Accept-Encoding")
	h.Set("Content-Length", strconv.Itoa(len(e.body)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(e.body)
	}
}
