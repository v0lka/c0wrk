package backend

// TLS fingerprint probing behind an effective proxy (ADR-180): the settings
// "Get" button follows the same dial path a saved pin will be verified on.
// The proxied leg tunnels through the operator's proxy — an HTTP CONNECT for
// http/https proxies (the target TLS handshake happens inside the tunnel),
// a SOCKS5 dial for socks5 — and handshakes TLS with verification
// deliberately skipped, because the fingerprint IS the payload. Direct dials
// keep fl1nt's llmtls.FetchFingerprint. fl1nt cannot be extended here (the
// probe is c0wrk-only for now), so the tunnel is implemented locally while
// every shared semantic — URL normalization, redaction, timeouts, the SPKI
// computation — mirrors llmtls/proxy.

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/v0lka/fl1nt/llmtls"
	"github.com/v0lka/fl1nt/proxy"
	socksproxy "golang.org/x/net/proxy"
)

// probeTLSCertificateThroughProxy performs an unverified TLS handshake with
// targetURL through the configured proxy and returns the leaf certificate's
// SPKI fingerprint. The PROXY leg trusts the same CA set the runtime proxy
// client (proxy.BuildTransport) configures from TLSCertDir, so a
// TLS-inspecting corporate proxy is reachable exactly like the chat path;
// the target handshake inside the tunnel is unverified on purpose.
func probeTLSCertificateThroughProxy(ctx context.Context, rawURL string, proxyCfg proxy.Config, logger *slog.Logger) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		// A *url.Error embeds the raw spelling (credentials included) —
		// surface only the underlying reason, like llmtls.FetchFingerprint.
		return "", fmt.Errorf("parsing URL: %w", probeURLErrorReason(err))
	}
	if parsed.Scheme != "https" {
		return "", fmt.Errorf("URL %q is not https — only https endpoints present a certificate to pin", redactedProbeURL(parsed))
	}
	host := parsed.Hostname()
	if host == "" {
		return "", fmt.Errorf("URL %q has no host", redactedProbeURL(parsed))
	}
	port := parsed.Port()
	if port == "" {
		port = "443"
	}
	addr := net.JoinHostPort(host, port)

	proxyURL, err := parseProbeProxyURL(proxyCfg.URL)
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, llmtls.FetchFingerprintTimeout)
	defer cancel()

	conn, err := dialProbeProxy(ctx, proxyURL, addr, proxyCfg, logger)
	if err != nil {
		return "", fmt.Errorf("proxy dial %s: %w", addr, err)
	}
	defer func() {
		if cerr := conn.Close(); cerr != nil && logger != nil {
			logger.Debug("closing proxied fingerprint probe connection", "error", cerr)
		}
	}()

	tlsConn := tls.Client(conn, &tls.Config{
		// The whole point is to READ the untrusted certificate; verification
		// is the user's next step (pinning it). #nosec G402.
		InsecureSkipVerify: true, // #nosec G402 -- deliberate: fetching the pin
		MinVersion:         tls.VersionTLS12,
		ServerName:         host,
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return "", fmt.Errorf("TLS handshake %s through the proxy: %w", addr, err)
	}
	certs := tlsConn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", errors.New("server presented no certificate")
	}
	return llmtls.SPKIFingerprint(certs[0]), nil
}

// dialProbeProxy opens the tunnel to targetAddr: an HTTP CONNECT for
// http/https proxies (the https proxy leg is itself TLS-wrapped with the
// configured CA pool), a SOCKS5 dial for socks5.
func dialProbeProxy(ctx context.Context, proxyURL *url.URL, targetAddr string, proxyCfg proxy.Config, logger *slog.Logger) (net.Conn, error) {
	switch proxyURL.Scheme {
	case "http", "https":
		conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", probeProxyAddr(proxyURL))
		if err != nil {
			return nil, err
		}
		if proxyURL.Scheme == "https" {
			secured := tls.Client(conn, &tls.Config{
				ServerName: proxyURL.Hostname(),
				RootCAs:    probeProxyCAPool(proxyCfg, logger),
				MinVersion: tls.VersionTLS12,
			})
			if err := secured.HandshakeContext(ctx); err != nil {
				_ = conn.Close()
				return nil, fmt.Errorf("proxy TLS handshake: %w", err)
			}
			conn = secured
		}
		if err := sendProbeConnect(ctx, conn, proxyURL, targetAddr); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	case "socks5":
		dialer, err := socksproxy.FromURL(&url.URL{
			Scheme: "socks5",
			User:   proxyURL.User,
			Host:   probeProxyAddr(proxyURL),
		}, nil)
		if err != nil {
			return nil, fmt.Errorf("building socks5 dialer: %w", err)
		}
		if cd, ok := dialer.(socksproxy.ContextDialer); ok {
			return cd.DialContext(ctx, "tcp", targetAddr)
		}
		return dialer.Dial("tcp", targetAddr)
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q (use http, https, or socks5)", proxyURL.Scheme)
	}
}

// sendProbeConnect writes an HTTP CONNECT through the proxy connection and
// requires a 200 reply before the tunnel may carry the TLS handshake. The
// request is built exactly like net/http's own proxy dialer (Opaque target
// authority), so the serialization is the wire-proven one. The exchange is
// deadline-bounded: req.Write and http.ReadResponse do not consult ctx, so
// a proxy that accepts TCP but never answers CONNECT would otherwise hang
// the probe until the TCP session dies.
func sendProbeConnect(ctx context.Context, conn net.Conn, proxyURL *url.URL, targetAddr string) error {
	// Reuse the probe's overall deadline for this phase only, then release
	// the connection — the target TLS handshake inside the tunnel is
	// governed by its own HandshakeContext deadline.
	if dl, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(dl); err != nil {
			return fmt.Errorf("bounding CONNECT exchange: %w", err)
		}
		defer func() { _ = conn.SetDeadline(time.Time{}) }()
	}
	req := (&http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: targetAddr},
		Host:   targetAddr,
		Header: make(http.Header),
	}).WithContext(ctx)
	if user := proxyURL.User; user != nil {
		password, _ := user.Password()
		credentials := user.Username() + ":" + password
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(credentials)))
	}
	if err := req.Write(conn); err != nil {
		return fmt.Errorf("writing CONNECT: %w", err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return fmt.Errorf("reading CONNECT response: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("proxy refused CONNECT: %s", response.Status)
	}
	return nil
}

// probeProxyAddr renders the proxy's dial address, defaulting the port the
// way a scheme implies (80 for http, 443 for https).
func probeProxyAddr(proxyURL *url.URL) string {
	if proxyURL.Port() != "" {
		return proxyURL.Host
	}
	if proxyURL.Scheme == "https" {
		return net.JoinHostPort(proxyURL.Hostname(), "443")
	}
	return net.JoinHostPort(proxyURL.Hostname(), "80")
}

// probeProxyCAPool resolves the CA set the proxy leg must trust — the same
// pool proxy.BuildTransport configures for the runtime dial paths, so the
// probe and the chat path see the proxy identically. No cert dir (or no
// usable certificates) means the system pool, like the runtime path. A
// transport that fails to build falls back to the system pool with a warn
// naming the failure — this is attended diagnostics only; the chat path
// refuses to dial on the same shape, so the reported pool never silently
// diverges from what a working request would trust.
func probeProxyCAPool(proxyCfg proxy.Config, logger *slog.Logger) *x509.CertPool {
	if proxyCfg.TLSCertDir == "" {
		return nil
	}
	transport, err := proxy.BuildTransport(proxyCfg, logger)
	if err != nil {
		if logger != nil {
			logger.Warn("failed to build the proxy transport for the CA-pool probe; reporting the system pool while the chat path refuses to dial",
				"error", err)
		}
		return nil
	}
	if transport == nil || transport.TLSClientConfig == nil {
		return nil
	}
	return transport.TLSClientConfig.RootCAs
}

// parseProbeProxyURL mirrors the runtime proxy URL normalization
// (proxy.BuildTransport): a scheme-less spelling is read as http; the
// supported schemes are http, https and socks5. Raw per-provider values
// never reach this parser — GetProviderTLSCertificate gates them through
// config.ValidateProviderProxyURL first (the same rules the save boundary
// enforces), so a scheme-less draft fails there. This lenient normalization
// serves the values the runtime itself normalizes: expanded ${VAR}
// references and the global posture, whose persisted spelling carries no
// shape gate.
func parseProbeProxyURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("empty proxy URL")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, probeURLErrorReason(err)
	}
	switch parsed.Scheme {
	case "http", "https", "socks5":
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q (use http, https, or socks5)", parsed.Scheme)
	}
	if parsed.Host == "" {
		return nil, errors.New("proxy URL has no host")
	}
	return parsed, nil
}

// probeURLErrorReason extracts the underlying cause of a *url.Error — its
// message embeds the full URL, which must not be echoed.
func probeURLErrorReason(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		return uerr.Err
	}
	return errors.New("invalid URL")
}

// redactedProbeURL renders a parsed URL for an error message without the
// parts that commonly carry a secret: userinfo is dropped and the query and
// fragment are removed (mirrors llmtls's display rule).
func redactedProbeURL(u *url.URL) string {
	if u == nil {
		return "[redacted URL]"
	}
	clean := *u
	clean.User = nil
	clean.RawQuery = ""
	clean.Fragment = ""
	return clean.Redacted()
}
