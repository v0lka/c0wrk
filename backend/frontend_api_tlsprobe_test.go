package backend

// Tests for the proxied TLS fingerprint probe (frontend_api_tlsprobe.go):
// the CONNECT tunnel reaches the target, the SPKI matches what a direct
// handshake sees, and a refused/dead tunnel fails closed with a
// credential-free error.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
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

// connectProxyHandler is the CONNECT-proxy body shared by the plain and
// TLS fixtures: it accepts CONNECT requests, dials the target and pipes
// bytes both ways. It handles exactly one CONNECT per connection — the only
// shape the probe issues.
func connectProxyHandler() http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	})
}

// newConnectProxy starts a minimal plain-HTTP CONNECT proxy.
func newConnectProxy(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(connectProxyHandler())
	t.Cleanup(srv.Close)
	return srv
}

// newTLSConnectProxy starts the same CONNECT proxy behind TLS with the
// given certificate — the https proxy leg the probe handshakes with the
// operator's CA pool (probeProxyCAPool).
func newTLSConnectProxy(t *testing.T, cert tls.Certificate) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(connectProxyHandler())
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	// Tests whose negative paths abort the proxy handshake on purpose (a
	// broken cert-dir expansion refusing the leg) would otherwise leak the
	// double's "TLS handshake error" line into the run — the deliberate
	// failure is asserted through the probe's error, not this log.
	srv.Config.ErrorLog = discardHTTPLogger()
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// writeProxyCA generates an ECDSA CA, writes it into dir (the shape
// proxy.loadCertPool reads) and returns the CA-signed certificate for
// 127.0.0.1/localhost — the identity a loopback https proxy presents.
func writeProxyCA(t *testing.T, dir string) tls.Certificate {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generating CA key: %v", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "c0wrk probe test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("creating CA certificate: %v", err)
	}

	proxyKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generating proxy key: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parsing CA certificate: %v", err)
	}
	proxyTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "c0wrk probe test proxy"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
		DNSNames:     []string{"localhost"},
	}
	proxyDER, err := x509.CreateCertificate(rand.Reader, proxyTemplate, caCert, &proxyKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("creating proxy certificate: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatalf("writing CA PEM: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(proxyKey)
	if err != nil {
		t.Fatalf("marshaling proxy key: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: proxyDER})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("loading proxy key pair: %v", err)
	}
	return pair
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

// A proxy that accepts the TCP connection but never answers the CONNECT
// must not hang the probe forever: the exchange is deadline-bounded by the
// probe's overall deadline (sendProbeConnect sets it on the conn — neither
// req.Write nor http.ReadResponse consults ctx), and it fails with a read
// timeout instead.
func TestSendProbeConnect_StallingProxyIsDeadlineBounded(t *testing.T) {
	// Accept and hold: no CONNECT response, ever.
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
			// Deliberately never writes: the CONNECT exchange stalls.
		}
	}()

	proxyURL, err := url.Parse("http://" + listener.Addr().String())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- sendProbeConnect(ctx, conn, proxyURL, "127.0.0.1:1")
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a stalling proxy must fail the CONNECT exchange")
		}
		if !strings.Contains(err.Error(), "reading CONNECT response") && !strings.Contains(err.Error(), "i/o timeout") {
			t.Errorf("error %q, want the bounded read timeout", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the CONNECT exchange hung past the ctx deadline — the deadline bound is not in effect")
	}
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

// A proxy transport that fails to build (here: a tls_cert_dir that is not a
// directory) must not silently report the system pool: the probe logs a warn
// naming the failure and falls back. This is attended diagnostics only — the
// chat path refuses to dial on the same shape — so the warn is what keeps
// the reported pool from silently diverging from what a working request
// would trust.
func TestProbeProxyCAPool_BuildFailureWarnsAndFallsBack(t *testing.T) {
	certFile := filepath.Join(t.TempDir(), "certs")
	if err := os.WriteFile(certFile, []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("write cert path: %v", err)
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	pool := probeProxyCAPool(proxy.Config{
		Enabled:    true,
		URL:        "http://127.0.0.1:1",
		TLSCertDir: certFile,
	}, logger)

	if pool != nil {
		t.Fatal("a failing transport must fall back to the system pool (nil), not report a custom one")
	}
	if !strings.Contains(buf.String(), "failed to build the proxy transport") {
		t.Fatalf("log = %q, want the build-failure warn", buf.String())
	}
}

// The no-cert-dir shape returns before any transport work: system pool, no
// log at all. An empty cert dir reaches fl1nt's certificate loader, which
// warns about finding no valid certificates before the system-pool fallback
// — that loader diagnostic is expected here, asserted at its source so the
// healthy shape stays explicit about the one warning it carries (and never
// takes the build-failure path this file's other test pins).
func TestProbeProxyCAPool_SystemPoolShapes(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	if pool := probeProxyCAPool(proxy.Config{Enabled: true, URL: "http://127.0.0.1:1"}, logger); pool != nil {
		t.Fatal("no cert dir must report the system pool (nil)")
	}
	if buf.String() != "" {
		t.Fatalf("no-cert-dir shape must not log, got %q", buf.String())
	}

	certDir := t.TempDir()
	if pool := probeProxyCAPool(proxy.Config{Enabled: true, URL: "http://127.0.0.1:1", TLSCertDir: certDir}, logger); pool != nil {
		t.Fatal("an empty cert dir has no usable certificates; the system pool (nil) is the report")
	}
	if !strings.Contains(buf.String(), "no valid certificates found") {
		t.Fatalf("log = %q, want the certificate loader's no-valid-certificates warn", buf.String())
	}
	if strings.Contains(buf.String(), "failed to build the proxy transport") {
		t.Fatalf("a cert-dir-empty shape must not take the build-failure path, got %q", buf.String())
	}
}
