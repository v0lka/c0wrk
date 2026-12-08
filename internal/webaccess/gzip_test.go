// SPDX-License-Identifier: Apache-2.0
//
// gzip_test.go — the response-compression matrix: threshold split (sub-KiB
// raw, larger streamed), identity without a gzip advert, the 200-only /
// pre-encoded / incompressible-type guards, /ws staying untouched, the
// static per-path cache (compressed once, replayed), Range/206 identity
// pass-through, and the ResponseController unwrap seam.

package webaccess

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// gzipDispatch extends the shared stub with a long-session history payload
// that crosses the gzip threshold on every response.
type gzipDispatch struct {
	stubDispatch
}

func (gzipDispatch) LoadSessionHistory(limit int) ([]string, error) {
	if limit <= 0 {
		limit = 64
	}
	msgs := make([]string, 0, limit)
	for i := range limit {
		msgs = append(msgs, fmt.Sprintf("message %04d: %s", i, strings.Repeat("payload ", 24)))
	}
	return msgs, nil
}

// doRaw performs a request with an explicit Accept-Encoding value (empty
// string sends none — Go's transport then auto-negotiates gzip and
// decompresses transparently, which is exactly the identity reference) and
// returns status, response headers and the drained body.
func doRaw(t *testing.T, client *http.Client, method, url, body, acceptEncoding string) (status int, header http.Header, respBody string) {
	t.Helper()
	var rdr io.Reader = http.NoBody
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, url, rdr)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

func gunzip(t *testing.T, data string) string {
	t.Helper()
	zr, err := gzip.NewReader(strings.NewReader(data))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = zr.Close() }()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	return string(out)
}

func staticCacheLen(m *staticGzip) int {
	n := 0
	m.cache.Range(func(any, any) bool { n++; return true })
	return n
}

// TestGzipRPCRoundTrip pins the acceptance pair: a large LoadSessionHistory
// response arrives as gunzip-identical gzip, while a request without a gzip
// advert (or with an explicit identity advert) receives raw bytes — and the
// sub-threshold envelopes on the same routes never compress.
func TestGzipRPCRoundTrip(t *testing.T) {
	srv, ts := newTestServer(t, func(o *Options) { o.Dispatch = gzipDispatch{} })
	client := loginClient(t, ts.URL, srv.AuthToken())

	// Identity reference: the transport auto-negotiates gzip and
	// decompresses transparently, so the drained body is the raw payload.
	rawStatus, _, raw := doRaw(t, client, http.MethodPost, ts.URL+"/api/rpc/LoadSessionHistory", `[64]`, "")
	if rawStatus != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rawStatus, raw)
	}
	if len(raw) <= gzipMinBytes {
		t.Fatalf("reference payload %d bytes must exceed the %d-byte threshold", len(raw), gzipMinBytes)
	}

	// Explicit gzip advert: the transport passes the encoded response
	// through untouched, so the test sees exactly what the wire carries.
	status, header, gz := doRaw(t, client, http.MethodPost, ts.URL+"/api/rpc/LoadSessionHistory", `[64]`, "gzip")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if ce := header.Get("Content-Encoding"); ce != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip", ce)
	}
	if vary := header.Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
		t.Errorf("Vary = %q, want Accept-Encoding", vary)
	}
	if cc := header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store (noStore must survive the wrapper)", cc)
	}
	if got := gunzip(t, gz); got != raw {
		t.Errorf("gunzipped payload differs from the identity response (%d vs %d bytes)", len(got), len(raw))
	}
	if len(gz) >= len(raw) {
		t.Errorf("compressed %d bytes not smaller than raw %d bytes", len(gz), len(raw))
	}

	// Explicit identity advert: byte-for-byte the raw payload.
	_, header, body := doRaw(t, client, http.MethodPost, ts.URL+"/api/rpc/LoadSessionHistory", `[64]`, "identity")
	if ce := header.Get("Content-Encoding"); ce != "" {
		t.Errorf("Content-Encoding = %q, want absent on identity", ce)
	}
	if body != raw {
		t.Errorf("identity payload differs from the reference (%d vs %d bytes)", len(body), len(raw))
	}

	// Sub-threshold envelopes on gzip-capable requests stay raw: the 404
	// unknown-method error and the tiny transport probe.
	status, header, body = doRaw(t, client, http.MethodPost, ts.URL+"/api/rpc/NoSuchMethod", `[]`, "gzip")
	if status != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", status)
	}
	if ce := header.Get("Content-Encoding"); ce != "" {
		t.Errorf("Content-Encoding = %q, want absent under the threshold", ce)
	}
	if body != `{"error":"unknown method \"NoSuchMethod\""}`+"\n" {
		t.Errorf("error envelope = %q, want raw uniform envelope", body)
	}
	status, header, _ = doRaw(t, client, http.MethodGet, ts.URL+"/api/transport", "", "gzip")
	if status != http.StatusOK {
		t.Fatalf("transport status = %d", status)
	}
	if ce := header.Get("Content-Encoding"); ce != "" {
		t.Errorf("transport Content-Encoding = %q, want absent under the threshold", ce)
	}
}

// TestGzipThresholdSplit walks the same route across the threshold: a tiny
// Echo finishes raw, a payload past gzipMinBytes streams through gzip with
// a gunzip-identical body.
func TestGzipThresholdSplit(t *testing.T) {
	srv, ts := newTestServer(t, func(o *Options) { o.Dispatch = gzipDispatch{} })
	client := loginClient(t, ts.URL, srv.AuthToken())

	_, _, tiny := doRaw(t, client, http.MethodPost, ts.URL+"/api/rpc/Echo", `["tiny"]`, "gzip")

	// The same Echo enlarged past the threshold.
	big := strings.Repeat("x", 4096)
	rawStatus, _, rawRef := doRaw(t, client, http.MethodPost, ts.URL+"/api/rpc/Echo", `["`+big+`"]`, "identity")
	if rawStatus != http.StatusOK {
		t.Fatalf("status = %d", rawStatus)
	}
	_, header, gz := doRaw(t, client, http.MethodPost, ts.URL+"/api/rpc/Echo", `["`+big+`"]`, "gzip")
	if ce := header.Get("Content-Encoding"); ce != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip past the threshold", ce)
	}
	if got := gunzip(t, gz); got != rawRef {
		t.Errorf("gunzipped Echo payload differs from the identity response")
	}

	// Sub-threshold response: raw even with the advert present.
	_, header, body := doRaw(t, client, http.MethodPost, ts.URL+"/api/rpc/Echo", `["tiny"]`, "gzip")
	if ce := header.Get("Content-Encoding"); ce != "" {
		t.Errorf("Content-Encoding = %q, want absent under the threshold", ce)
	}
	if body != tiny {
		t.Errorf("tiny Echo = %q, want raw %q", body, tiny)
	}
}

// TestWsNeverCompressed checks the /ws route sits outside the gzip wrap:
// even a gzip-advertising same-origin request gets the plain non-upgrade
// rejection, and the handshake path keeps its pre-gzip behavior (the full
// upgrade matrix lives in ws_test.go).
func TestWsNeverCompressed(t *testing.T) {
	srv, ts := newTestServer(t, nil)
	client := loginClient(t, ts.URL, srv.AuthToken())

	// /ws enforces same-origin on the upgrade request itself, so the probe
	// carries the server's own origin and no Sec-WebSocket-Key.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/ws", http.NoBody)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Origin", ts.URL)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	if resp.Header.Get("Content-Encoding") != "" {
		t.Errorf("Content-Encoding = %q, /ws must never be compressed", resp.Header.Get("Content-Encoding"))
	}
	if string(body) != `{"error":"websocket upgrade required"}`+"\n" {
		t.Errorf("ws rejection = %q, want the plain envelope", body)
	}
}

// TestGzipGuardMatrix drives the response writer directly across every
// passthrough guard and the threshold decision.
func TestGzipGuardMatrix(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		contentEnc  string
		status      int
		payload     []byte
		wantCE      string
	}{
		{"sub-threshold stays raw", "application/json", "", 200, bytes.Repeat([]byte("x"), 512), ""},
		{"past threshold streams", "application/json", "", 200, bytes.Repeat([]byte("x"), 2048), "gzip"},
		{"non-200 passes through", "application/json", "", 500, bytes.Repeat([]byte("x"), 2048), ""},
		{"pre-encoded passes through", "application/json", "br", 200, bytes.Repeat([]byte("x"), 2048), "br"},
		{"png passes through", "image/png", "", 200, bytes.Repeat([]byte{0x89}, 2048), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			gw := newGzipResponseWriter(rec, gzipRPCLevel, nil, nil)
			defer gw.done()
			h := gw.Header()
			h.Set("Content-Type", tc.contentType)
			if tc.contentEnc != "" {
				h.Set("Content-Encoding", tc.contentEnc)
			}
			gw.WriteHeader(tc.status)
			if _, err := gw.Write(tc.payload); err != nil {
				t.Fatalf("write: %v", err)
			}
			gw.done()

			if ce := rec.Header().Get("Content-Encoding"); ce != tc.wantCE {
				t.Errorf("Content-Encoding = %q, want %q", ce, tc.wantCE)
			}
			if tc.wantCE == "gzip" {
				if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
					t.Errorf("Vary = %q, want Accept-Encoding", vary)
				}
				if got := gunzip(t, rec.Body.String()); got != string(tc.payload) {
					t.Errorf("gunzipped body differs from the payload")
				}
			} else if tc.contentEnc == "" && !bytes.Equal(rec.Body.Bytes(), tc.payload) {
				t.Errorf("identity body differs from the payload")
			}
			// Content-Length is dropped exactly when the body deflates.
			if cl := rec.Header().Get("Content-Length"); tc.wantCE == "gzip" && cl != "" {
				t.Errorf("Content-Length = %q, want dropped on gzip", cl)
			}
		})
	}
}

// TestGzipImplicitStatusAndLength checks the implicit-200 write path and the
// exact raw Content-Length on a sub-threshold response.
func TestGzipImplicitStatusAndLength(t *testing.T) {
	t.Run("implicit 200 streams", func(t *testing.T) {
		rec := httptest.NewRecorder()
		gw := newGzipResponseWriter(rec, gzipRPCLevel, nil, nil)
		payload := []byte(`{"big":` + strings.Repeat(`"y",`, 300) + `"end":1}`)
		gw.Header().Set("Content-Type", "application/json")
		if _, err := gw.Write(payload); err != nil {
			t.Fatalf("write: %v", err)
		}
		gw.done()
		if rec.Code != http.StatusOK {
			t.Errorf("code = %d, want implicit 200", rec.Code)
		}
		if ce := rec.Header().Get("Content-Encoding"); ce != "gzip" {
			t.Errorf("Content-Encoding = %q, want gzip", ce)
		}
		if got := gunzip(t, rec.Body.String()); got != string(payload) {
			t.Errorf("gunzipped body differs from the payload")
		}
	})
	t.Run("sub-threshold carries exact length", func(t *testing.T) {
		rec := httptest.NewRecorder()
		gw := newGzipResponseWriter(rec, gzipRPCLevel, nil, nil)
		payload := []byte(`{"error":"small envelope"}` + "\n")
		gw.Header().Set("Content-Type", "application/json")
		gw.WriteHeader(http.StatusOK)
		if _, err := gw.Write(payload); err != nil {
			t.Fatalf("write: %v", err)
		}
		gw.done()
		if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(len(payload)) {
			t.Errorf("Content-Length = %q, want %d", cl, len(payload))
		}
		if rec.Body.String() != string(payload) {
			t.Errorf("body = %q, want the raw payload", rec.Body.String())
		}
	})
}

// deadlineRecorder adds the deadliner a real connection carries; the
// assertion is that the wrapper's Unwrap reaches it.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlineSet bool
}

func (w *deadlineRecorder) SetReadDeadline(time.Time) error {
	w.deadlineSet = true
	return nil
}

// TestGzipUnwrapReachesConnection pins the Unwrap seam: route middleware
// (armReadDeadline) reaches the connection's deadlines through the wrapper.
func TestGzipUnwrapReachesConnection(t *testing.T) {
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	gw := newGzipResponseWriter(w, gzipRPCLevel, nil, nil)
	if err := http.NewResponseController(gw).SetReadDeadline(time.Now()); err != nil {
		t.Fatalf("SetReadDeadline through the wrapper: %v", err)
	}
	if !w.deadlineSet {
		t.Fatal("SetReadDeadline never reached the wrapped writer")
	}
}

// TestStaticGzipCacheAndRange exercises the SPA tree: first request
// compresses and caches, later hits replay the cached bytes even after the
// source mutates, non-compressible types and Range slices stay identity.
func TestStaticGzipCacheAndRange(t *testing.T) {
	appJS := []byte(strings.Repeat("console.log('app-line');\n", 120))
	logo := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n'}, make([]byte, 2048)...)
	woff := bytes.Repeat([]byte("wOF2junk"), 256)
	tree := fstest.MapFS{
		"index.html":       &fstest.MapFile{Data: []byte("<html>" + strings.Repeat("spa shell ", 120) + "</html>")},
		"assets/app.js":    &fstest.MapFile{Data: appJS},
		"assets/logo.png":  &fstest.MapFile{Data: logo},
		"fonts/font.woff2": &fstest.MapFile{Data: woff},
	}
	srv, ts := newTestServer(t, func(o *Options) { o.Static = tree; o.CSP = cspStamper })
	client := &http.Client{}

	// First request compresses at the static level and caches.
	status, header, gz := doRaw(t, client, http.MethodGet, ts.URL+"/assets/app.js", "", "gzip")
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if ce := header.Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", ce)
	}
	if ct := header.Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Errorf("Content-Type = %q, want text/javascript", ct)
	}
	if vary := header.Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
		t.Errorf("Vary = %q, want Accept-Encoding", vary)
	}
	if csp := header.Get("Content-Security-Policy"); csp == "" {
		t.Errorf("CSP header missing on the gzipped static response")
	}
	if got := gunzip(t, gz); got != string(appJS) {
		t.Errorf("gunzipped asset differs from the source")
	}
	if n := staticCacheLen(srv.staticGz); n != 1 {
		t.Fatalf("cache entries = %d, want 1 after the first asset", n)
	}

	// Range request: identity pass-through, never cached.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/assets/app.js", http.NoBody)
	if err != nil {
		t.Fatalf("range request: %v", err)
	}
	req.Header.Set("Range", "bytes=0-9")
	req.Header.Set("Accept-Encoding", "gzip")
	rangeResp, err := client.Do(req)
	if err != nil {
		t.Fatalf("range do: %v", err)
	}
	rangeBody := new(bytes.Buffer)
	if _, err := io.Copy(rangeBody, rangeResp.Body); err != nil {
		t.Fatalf("range body: %v", err)
	}
	_ = rangeResp.Body.Close()
	if rangeResp.StatusCode != http.StatusPartialContent {
		t.Errorf("range status = %d, want 206", rangeResp.StatusCode)
	}
	if ce := rangeResp.Header.Get("Content-Encoding"); ce != "" {
		t.Errorf("range Content-Encoding = %q, want identity", ce)
	}
	if rangeBody.String() != string(appJS[:10]) {
		t.Errorf("range body = %q, want the raw slice", rangeBody.String())
	}

	// Non-compressible types pass through identity and are never cached.
	for _, path := range []string{"/assets/logo.png", "/fonts/font.woff2"} {
		_, header, body := doRaw(t, client, http.MethodGet, ts.URL+path, "", "gzip")
		if ce := header.Get("Content-Encoding"); ce != "" {
			t.Errorf("%s Content-Encoding = %q, want identity", path, ce)
		}
		if body != treeMustRead(t, tree, strings.TrimPrefix(path, "/")) {
			t.Errorf("%s body differs from the source", path)
		}
	}
	if n := staticCacheLen(srv.staticGz); n != 1 {
		t.Errorf("cache entries = %d, want 1 (non-compressible types must not cache)", n)
	}

	// Second request replays the cache: mutate the source under the entry
	// and prove the response still carries the original bytes.
	tree["assets/app.js"] = &fstest.MapFile{Data: []byte("mutated-after-cache")}
	_, header, gz2 := doRaw(t, client, http.MethodGet, ts.URL+"/assets/app.js", "", "gzip")
	if ce := header.Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("cached Content-Encoding = %q, want gzip", ce)
	}
	if got := gunzip(t, gz2); got != string(appJS) {
		t.Errorf("cached response served %q, want the cached original", got)
	}
	if n := staticCacheLen(srv.staticGz); n != 1 {
		t.Errorf("cache entries = %d, want 1 (the hit must not re-store)", n)
	}
	// The identity path still reads the live tree — the mutation is real.
	_, _, live := doRaw(t, client, http.MethodGet, ts.URL+"/assets/app.js", "", "identity")
	if live != "mutated-after-cache" {
		t.Errorf("identity path served %q, want the mutated source", live)
	}

	// The SPA root (directory → index.html) compresses and caches too.
	_, header, gzRoot := doRaw(t, client, http.MethodGet, ts.URL+"/", "", "gzip")
	if ce := header.Get("Content-Encoding"); ce != "gzip" {
		t.Errorf("root Content-Encoding = %q, want gzip", ce)
	}
	if got := gunzip(t, gzRoot); !strings.HasPrefix(got, "<html>") {
		t.Errorf("root body = %q, want the index shell", got)
	}

	// HEAD replays the cache without a body.
	headReq, err := http.NewRequestWithContext(context.Background(), http.MethodHead, ts.URL+"/assets/app.js", http.NoBody)
	if err != nil {
		t.Fatalf("head request: %v", err)
	}
	headReq.Header.Set("Accept-Encoding", "gzip")
	headResp, err := client.Do(headReq)
	if err != nil {
		t.Fatalf("head do: %v", err)
	}
	headBody := new(bytes.Buffer)
	if _, err := io.Copy(headBody, headResp.Body); err != nil {
		t.Fatalf("head body: %v", err)
	}
	_ = headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || headResp.Header.Get("Content-Encoding") != "gzip" {
		t.Errorf("head = %d / %q, want 200 with gzip encoding",
			headResp.StatusCode, headResp.Header.Get("Content-Encoding"))
	}
	if headBody.Len() != 0 {
		t.Errorf("head carried a body of %d bytes", headBody.Len())
	}
}

func treeMustRead(t *testing.T, tree fstest.MapFS, name string) string {
	t.Helper()
	f, err := tree.Open(name)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

// BenchmarkGzipJSONLevels informs the gzipRPCLevel choice against a
// realistic long-session history payload (the load-bearing decision: keep
// BestSpeed for interactive latency unless the default wins clearly).
func BenchmarkGzipJSONLevels(b *testing.B) {
	msgs := make([]map[string]string, 0, 64)
	for i := range 64 {
		text := fmt.Sprintf("message %04d: %s", i, strings.Repeat("payload ", 24))
		switch i % 4 {
		case 0: // a short user turn
			text = fmt.Sprintf("message %04d: run the tests again", i)
		case 1: // a long assistant answer with mixed prose
			text = fmt.Sprintf("message %04d: the plan covers steps %d-%d. %s", i, i, i+3,
				strings.Repeat("The executor walks the DAG lane by lane, verifying each item. ", 14))
		case 2: // a tool-result blob (base64-ish, less compressible)
			text = fmt.Sprintf("message %04d: result=%s", i,
				strings.Repeat("QmFzZTY0IG91dHB1dCBmcm9tIHRvb2w=", 12))
		}
		msgs = append(msgs, map[string]string{
			"id":   fmt.Sprintf("m%04d", i),
			"role": [4]string{"user", "assistant", "tool", "system"}[i%4],
			"text": text,
		})
	}
	payload, err := json.Marshal(msgs)
	if err != nil {
		b.Fatalf("marshal: %v", err)
	}
	for _, tc := range []struct {
		name  string
		level int
	}{
		{"BestSpeed", gzip.BestSpeed},
		{"Default", gzip.DefaultCompression},
	} {
		b.Run(tc.name, func(b *testing.B) {
			zw := gzip.NewWriter(io.Discard)
			var size int
			b.SetBytes(int64(len(payload)))
			b.ReportAllocs()
			for b.Loop() {
				var buf bytes.Buffer
				zw.Reset(&buf)
				if _, err := zw.Write(payload); err != nil {
					b.Fatalf("write: %v", err)
				}
				if err := zw.Close(); err != nil {
					b.Fatalf("close: %v", err)
				}
				size = buf.Len()
			}
			b.ReportMetric(float64(size)/float64(len(payload)), "ratio")
		})
	}
}
