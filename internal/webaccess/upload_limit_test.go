// SPDX-License-Identifier: Apache-2.0
//
// upload_limit_test.go — the per-method RPC body limit: upload-carrying
// methods (AttachFileContent) accept bodies up to maxUploadBodyBytes while
// every other method keeps the default maxBodyBytes.
package webaccess

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
)

// attachProbeDispatch mirrors the real AttachFileContent shape so the raised
// limit can be exercised through the full HTTP path (the method must EXIST on
// the dispatch target, or handleRPC 404s before the body is ever read).
type attachProbeDispatch struct{}

func (attachProbeDispatch) Echo(s string) string { return "echo:" + s }

func (attachProbeDispatch) AttachFileContent(sessionID, fileName, mimeType string, data []byte) string {
	return fmt.Sprintf("%s/%s/%s/%d", sessionID, fileName, mimeType, len(data))
}

// TestUploadMethodBodyLimit: a body between the default and the upload cap is
// accepted for AttachFileContent and still rejected (413) for an ordinary
// method on the same server; the payload arrives intact as a base64 []byte.
func TestUploadMethodBodyLimit(t *testing.T) {
	_, ts := newTestServer(t, func(o *Options) { o.Dispatch = attachProbeDispatch{} })
	base := ts.URL
	client := loginClient(t, base, "static-test-token-0123456789")

	// Strictly between the two limits: past maxBodyBytes (so ordinary methods
	// must refuse it) yet well under maxUploadBodyBytes (so the upload method
	// must accept it). The byte value is chosen to be valid inside a JSON
	// string as-is.
	big := strings.Repeat("a", int(maxBodyBytes)+1)

	t.Run("ordinary method keeps the default cap", func(t *testing.T) {
		resp := doJSON(t, client, "POST", base+"/api/rpc/Echo", `["`+big+`"]`)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("status = %d, want 413", resp.StatusCode)
		}
	})

	t.Run("upload method accepts the raised cap", func(t *testing.T) {
		// The base64 of 1 MiB + 1 'a's is ~1.37 MiB — past the default cap,
		// far under the upload cap. arg4 is a base64 string: the wire form of
		// a Go []byte argument.
		payload := `["sess-1","shot.png","image/png","` +
			base64.StdEncoding.EncodeToString([]byte(big)) + `"]`
		resp := doJSON(t, client, "POST", base+"/api/rpc/AttachFileContent", payload)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("status = %d, want 200", resp.StatusCode)
		}
	})

	t.Run("upload method still refuses bodies above its cap", func(t *testing.T) {
		over := strings.Repeat("a", int(maxUploadBodyBytes)+1)
		resp := doJSON(t, client, "POST", base+"/api/rpc/AttachFileContent", `["`+over+`"]`)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("status = %d, want 413", resp.StatusCode)
		}
	})
}

// bodyLimitFor routes every non-upload method to maxBodyBytes.
func TestBodyLimitForDefaults(t *testing.T) {
	if got := bodyLimitFor("Echo"); got != maxBodyBytes {
		t.Errorf("bodyLimitFor(Echo) = %d, want %d", got, maxBodyBytes)
	}
	if got := bodyLimitFor("AttachFileContent"); got != maxUploadBodyBytes {
		t.Errorf("bodyLimitFor(AttachFileContent) = %d, want %d", got, maxUploadBodyBytes)
	}
}

// TestBodyLimitClosesConnection pins the MaxBytesReader seam through the
// gzip wrapper: the reader must receive the server's base writer, or its
// unexported requestTooLarge signal never lands — the 413 stays correct but
// the server drains the oversize body and keeps the connection open for
// reuse instead of closing it. The close is observed on the wire as the
// transport's inability to reuse the connection for the NEXT request
// (httptrace.GotConnInfo.Reused=false); resp.Header cannot carry it because
// Connection is a hop-by-hop header the transport strips.
func TestBodyLimitClosesConnection(t *testing.T) {
	_, ts := newTestServer(t, func(o *Options) { o.Dispatch = attachProbeDispatch{} })
	base := ts.URL
	client := loginClient(t, base, "static-test-token-0123456789")
	big := strings.Repeat("a", int(maxBodyBytes)+1)

	for _, tc := range []struct{ advert, name string }{
		{"gzip", "through the gzip wrapper"},
		{"", "identity path (no wrapper)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// DisableCompression keeps the transport from injecting its own
			// Accept-Encoding: gzip, so the empty-advert subtest really walks
			// the unwrapped identity path.
			client.Transport = &http.Transport{DisableCompression: tc.advert == ""}
			oversize := func() {
				t.Helper()
				req, err := http.NewRequestWithContext(context.Background(),
					http.MethodPost, base+"/api/rpc/Echo", strings.NewReader(`["`+big+`"]`))
				if err != nil {
					t.Fatalf("request: %v", err)
				}
				req.Header.Set("Content-Type", "application/json")
				if tc.advert != "" {
					req.Header.Set("Accept-Encoding", tc.advert)
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Fatalf("do: %v", err)
				}
				defer func() { _ = resp.Body.Close() }()
				if resp.StatusCode != http.StatusRequestEntityTooLarge {
					t.Errorf("status = %d, want 413", resp.StatusCode)
				}
			}

			// First request: must close the server connection (requestTooLarge
			// landed on the base writer), so the follow-up request cannot
			// reuse it.
			oversize()
			var gotConn httptrace.GotConnInfo
			trace := &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { gotConn = i }}
			req, err := http.NewRequestWithContext(
				httptrace.WithClientTrace(context.Background(), trace),
				http.MethodPost, base+"/api/rpc/Echo", strings.NewReader(`["x"]`))
			if err != nil {
				t.Fatalf("follow-up request: %v", err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("follow-up do: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("follow-up status = %d, want 200", resp.StatusCode)
			}
			if gotConn.Reused {
				t.Error("connection reused after the oversize 413 — requestTooLarge never reached the base writer, the server kept the connection open")
			}
		})
	}
}

// TestBaseWriterUnwrapsMiddlewareChains pins the unwrap loop itself: a
// nested wrapper chain collapses to the underlying writer, an already-base
// writer is returned unchanged.
func TestBaseWriterUnwrapsMiddlewareChains(t *testing.T) {
	var base http.ResponseWriter = httptest.NewRecorder()
	w := base
	for range 3 {
		w = newGzipResponseWriter(w, nil, nil)
	}
	if got := baseWriter(w); got != base {
		t.Fatal("baseWriter did not reach the underlying writer through three wrappers")
	}
	if got := baseWriter(base); got != base {
		t.Fatal("baseWriter must return an already-base writer unchanged")
	}
}
