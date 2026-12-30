package backend

// Tests for the proxied TLS fingerprint probe (frontend_api_tlsprobe.go):
// the CONNECT tunnel reaches the target, the SPKI matches what a direct
// handshake sees, and a refused/dead tunnel fails closed with a
// credential-free error.

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/llmtls"
	"github.com/v0lka/fl1nt/proxy"
)

// discardHTTPLogger silences a test server's handshake-error log — the
// probe's deliberate failures provoke rejected handshakes server-side.
func discardHTTPLogger() *log.Logger {
	return log.New(io.Discard, "", 0)
}

// newConnectProxy starts a minimal HTTP CONNECT proxy: it accepts CONNECT
// requests, dials the target and pipes bytes both ways. It handles exactly
// one CONNECT per connection — the only shape the probe issues.
func newConnectProxy(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		target := r.URL.Opaque
		if target == "" {
			target = r.URL.Host
		}
		if target == "" {
			target = r.Host
		}
		upstream, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(r.Context(), "tcp", target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
			_ = conn.Close()
			_ = upstream.Close()
			return
		}
		go func() {
			_, _ = io.Copy(upstream, conn)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(conn, upstream)
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The probe through an http CONNECT proxy must see the same SPKI a direct
// handshake sees — the fingerprint it returns is exactly what a saved pin
// will be verified against on this path (ADR-179).
func TestProbeTLSCertificateThroughProxy_HTTPConnect(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	want := llmtls.SPKIFingerprint(srv.Certificate())
	proxySrv := newConnectProxy(t)

	fp, err := probeTLSCertificateThroughProxy(context.Background(), srv.URL,
		proxy.Config{Enabled: true, URL: proxySrv.URL}, nil)
	if err != nil {
		t.Fatalf("probe through the CONNECT proxy: %v", err)
	}
	if fp != want {
		t.Errorf("fingerprint = %q, want %q", fp, want)
	}
}

// A proxy that refuses the CONNECT must fail the probe closed — and the
// error must not echo the target spelling beyond what the dial path needs.
func TestProbeTLSCertificateThroughProxy_RefusedTunnel(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(proxySrv.Close)

	_, err := probeTLSCertificateThroughProxy(context.Background(), srv.URL,
		proxy.Config{Enabled: true, URL: proxySrv.URL}, nil)
	if err == nil {
		t.Fatal("a refused CONNECT must fail the probe")
	}
	if !strings.Contains(err.Error(), "refused CONNECT") {
		t.Errorf("error %q should name the refusal", err)
	}
}

// A dead proxy fails the probe with a dial error (no fallback to a direct
// dial — the operator asked for the proxy path).
func TestProbeTLSCertificateThroughProxy_DeadProxy(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	srv.Config.ErrorLog = discardHTTPLogger()

	if _, err := probeTLSCertificateThroughProxy(context.Background(), srv.URL,
		proxy.Config{Enabled: true, URL: "http://127.0.0.1:1"}, nil); err == nil {
		t.Fatal("a dead proxy must fail the probe")
	}
}

// Non-https targets are rejected up front, exactly like the direct probe.
func TestProbeTLSCertificateThroughProxy_RejectsNonHTTPS(t *testing.T) {
	_, err := probeTLSCertificateThroughProxy(context.Background(), "http://example.invalid/v1",
		proxy.Config{Enabled: true, URL: "http://127.0.0.1:1"}, nil)
	if err == nil || !strings.Contains(err.Error(), "not https") {
		t.Fatalf("err = %v, want a not-https rejection", err)
	}
}

// The probe URL normalization mirrors the runtime proxy parsing.
func TestParseProbeProxyURL(t *testing.T) {
	t.Run("scheme-less becomes http", func(t *testing.T) {
		u, err := parseProbeProxyURL("proxy.lan:3128")
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if u.Scheme != "http" || u.Host != "proxy.lan:3128" {
			t.Errorf("scheme/host = %q/%q, want http/proxy.lan:3128", u.Scheme, u.Host)
		}
	})
	t.Run("socks5 accepted", func(t *testing.T) {
		if _, err := parseProbeProxyURL("socks5://127.0.0.1:1080"); err != nil {
			t.Fatalf("parse: %v", err)
		}
	})
	t.Run("unsupported scheme rejected", func(t *testing.T) {
		if _, err := parseProbeProxyURL("ftp://proxy.lan:21"); err == nil {
			t.Fatal("ftp must be rejected")
		}
	})
	t.Run("empty rejected", func(t *testing.T) {
		if _, err := parseProbeProxyURL(""); err == nil {
			t.Fatal("empty must be rejected")
		}
	})
}

// Proxy dial addresses default the port per scheme.
func TestProbeProxyAddr(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"http://proxy.lan:3128", "proxy.lan:3128"},
		{"http://proxy.lan", "proxy.lan:80"},
		{"https://proxy.lan", "proxy.lan:443"},
	} {
		u, err := parseProbeProxyURL(tc.raw)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.raw, err)
		}
		if got := probeProxyAddr(u); got != tc.want {
			t.Errorf("probeProxyAddr(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
