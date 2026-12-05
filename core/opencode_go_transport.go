package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/v0lka/c0wrk/core/version"
)

const openCodeGoBasePath = "/inference/go/openai/v1"
const openCodeGoSessionHeader = "X-OpenCode-Session"

type openCodeGoSessionKey struct{}

// WithOpenCodeGoSession associates a shared-router call with a known dialogue.
// See specs/domains/llm-providers.md#opencode-go.
func WithOpenCodeGoSession(ctx context.Context, sessionID string) context.Context {
	if sessionID == "" {
		return ctx
	}
	sum := sha256.Sum256([]byte("c0wrk/opencode-go/session/" + sessionID))
	return context.WithValue(ctx, openCodeGoSessionKey{}, hex.EncodeToString(sum[:]))
}

func openCodeGoSessionFromContext(ctx context.Context) string {
	id, _ := ctx.Value(openCodeGoSessionKey{}).(string)
	return id
}

func withOpenCodeGoOperation(ctx context.Context) context.Context {
	if openCodeGoSessionFromContext(ctx) != "" {
		return ctx
	}
	return context.WithValue(ctx, openCodeGoSessionKey{}, uuid.NewString())
}

func isOpenCodeGoBaseURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && isOpenCodeGoURL(u) && strings.TrimSuffix(u.EscapedPath(), "/") == openCodeGoBasePath
}

func isOpenCodeGoURL(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.Opaque == "" && u.User == nil &&
		isOpenCodeGoAuthority(u.Host) && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func isOpenCodeGoAuthority(host string) bool {
	return strings.EqualFold(host, "opencode.ai") || strings.EqualFold(host, "opencode.ai:443")
}

// openCodeGoClient layers endpoint-scoped identity onto the selected inference client.
// See specs/domains/llm-providers.md#opencode-go.
func openCodeGoClient(base *http.Client, sessionID string) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	client := *base
	next := base.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	client.Transport = openCodeGoTransport{next: next, sessionID: sessionID}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &client
}

type openCodeGoTransport struct {
	next      http.RoundTripper
	sessionID string
}

func (t openCodeGoTransport) CloseIdleConnections() {
	if closer, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (t openCodeGoTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && isOpenCodeGoURL(req.URL) &&
		(req.Host == "" || isOpenCodeGoAuthority(req.Host)) {
		switch req.URL.EscapedPath() {
		case openCodeGoBasePath + "/chat/completions", openCodeGoBasePath + "/responses":
			req = req.Clone(req.Context())
			if req.Header == nil {
				req.Header = make(http.Header)
			}
			req.Header.Set("User-Agent", "c0wrk/"+version.Version)
			id := t.sessionID
			if id == "" {
				id = openCodeGoSessionFromContext(req.Context())
			}
			if id != "" {
				req.Header.Set(openCodeGoSessionHeader, id)
			}
		}
	}
	return t.next.RoundTrip(req)
}
