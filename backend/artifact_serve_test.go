package backend

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core"
)

// This file pins the artifact route's backend seams (ADR-154): the
// fail-open fragment lookup over the answer_presentations table
// (AnswerArtifactFragmentLookup — the desktop /c0wrk-artifact/ route's
// injected fragment source) and the active theme's CSS resolution
// (ArtifactThemeCSS — built-ins, custom slugs, and every fail-soft path).

// TestAnswerArtifactFragmentLookup pins the lookup contract: only a
// generated row with a non-empty fragment is served; unknown tasks, declined
// rows, an uninitialized API or store, and store errors all answer
// found=false (the route renders 404, never 500).
func TestAnswerArtifactFragmentLookup(t *testing.T) {
	h := newAnswerPresentAPIHarness(t)
	const sessionID = "ans-api-session" // the harness's seeded session

	if _, err := h.store.SaveAnswerPresentation(context.Background(), sessionID, core.AnswerPresentation{
		AnswerID: "task-generated",
		Category: core.AnswerCategoryPlan,
		Status:   core.AnswerStatusGenerated,
		HTML:     "<p>the fragment</p>",
	}); err != nil {
		t.Fatalf("SaveAnswerPresentation(generated): %v", err)
	}
	if _, err := h.store.SaveAnswerPresentation(context.Background(), sessionID, core.AnswerPresentation{
		AnswerID: "task-declined",
		Category: core.AnswerCategoryProse,
		Status:   core.AnswerStatusDeclined,
	}); err != nil {
		t.Fatalf("SaveAnswerPresentation(declined): %v", err)
	}

	lookup := AnswerArtifactFragmentLookup(h.f)

	fragment, found := lookup(context.Background(), "task-generated")
	if !found || fragment != "<p>the fragment</p>" {
		t.Errorf("lookup(generated) = (%q, %v), want the row's fragment verbatim", fragment, found)
	}
	if _, found := lookup(context.Background(), "task-declined"); found {
		t.Error("lookup(declined) must not serve (a decline carries no fragment)")
	}
	if _, found := lookup(context.Background(), "no-such-task"); found {
		t.Error("lookup(unknown) must not serve")
	}

	// Uninitialized surfaces: the route can serve before Startup finishes.
	if _, found := AnswerArtifactFragmentLookup(nil)(context.Background(), "task-generated"); found {
		t.Error("lookup(nil api) must not serve")
	}
	if _, found := AnswerArtifactFragmentLookup(&FrontendAPI{})(context.Background(), "task-generated"); found {
		t.Error("lookup(no store) must not serve")
	}
}

// TestAnswerArtifactFragmentLookup_StoreErrorFailsOpen pins the fail-open
// store path: once the shared pool is closed underneath the store, the read
// errors — and the lookup absorbs it into found=false, never surfacing a 500
// on the route.
func TestAnswerArtifactFragmentLookup_StoreErrorFailsOpen(t *testing.T) {
	f, _, _ := newTestAPI(t)
	db := openProjectSwitchTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := project.NewSQLiteProjectStore(db); err != nil {
		t.Fatalf("project store: %v", err)
	}
	store, err := session.NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}
	f.store = store
	if err := db.Close(); err != nil { // sql.DB.Close is idempotent; safe in cleanup too
		t.Fatalf("close db: %v", err)
	}
	if _, found := AnswerArtifactFragmentLookup(f)(context.Background(), "task-x"); found {
		t.Error("a store read failure must answer found=false")
	}
}

// TestArtifactThemeCSS pins the theme resolution: built-ins select the kind
// and add no custom block; a valid custom theme re-sanitizes and returns its
// canonical :root block plus its kind; every failure path fails soft to the
// dark base.
func TestArtifactThemeCSS(t *testing.T) {
	dir := t.TempDir()
	writeTheme := func(name, css string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(css), 0o644); err != nil {
			t.Fatalf("write theme %s: %v", name, err)
		}
	}
	writeTheme("nord.css", "/* c0wrk-theme: Nord | dark */\n:root { --color-background: #2e3440; --color-foreground: #d8dee9; }\n")
	writeTheme("paper.css", "/* c0wrk-theme: Paper | light */\n:root { --color-background: #faf8f2; --color-foreground: #3a3a38; color-scheme: light }\n")
	writeTheme("hostile.css", "/* c0wrk-theme: Hostile | dark */\n:root { --color-background: \"</style><script>alert(1)</script>\"; --color-foreground: #fff; }\n")
	writeTheme("invalid.css", ":root { --color-foreground: #fff; }\n") // missing --color-background

	cases := []struct {
		name     string
		themeID  string
		wantCSS  string
		wantKind string
	}{
		{"absent", "", "", "dark"},
		{"default dark", "default-dark", "", "dark"},
		{"default light", "default-light", "", "light"},
		{"unknown slug", "no-such-theme", "", "dark"},
		{"path-shaped id", "..", "", "dark"},
		{"traversal attempt", "nord%2f..%2fetc", "", "dark"},
		{"uppercase slug", "NORD", "--color-background: #2e3440", "dark"},
		{"custom dark", "nord", "--color-background: #2e3440", "dark"},
		{"custom light", "paper", "--color-background: #faf8f2", "light"},
		{"style breakout rejected", "hostile", "", "dark"},
		{"sanitizer rejection", "invalid", "", "dark"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			css, kind := ArtifactThemeCSS(dir, tc.themeID)
			if kind != tc.wantKind {
				t.Errorf("kind = %q, want %q", kind, tc.wantKind)
			}
			if tc.wantCSS == "" && css != "" {
				t.Errorf("css = %q, want none (fail-soft)", css)
			}
			if tc.wantCSS != "" && !strings.Contains(css, tc.wantCSS) {
				t.Errorf("css = %q, want it to contain %q", css, tc.wantCSS)
			}
			if strings.Contains(css, "<") {
				t.Error("the resolved CSS must never carry '<' (the wrapper composes a document string)")
			}
		})
	}
}

// TestArtifactThemeCSS_Oversize pins the size cap: a theme file beyond
// maxThemeCSSSize fails soft to the dark base rather than being read into
// the wrapper.
func TestArtifactThemeCSS_Oversize(t *testing.T) {
	dir := t.TempDir()
	big := ":root { --color-background: #000; --color-foreground: #fff; --color-x: " + strings.Repeat("a", maxThemeCSSSize) + "; }"
	if err := os.WriteFile(filepath.Join(dir, "big.css"), []byte(big), 0o644); err != nil {
		t.Fatalf("write big theme: %v", err)
	}
	css, kind := ArtifactThemeCSS(dir, "big")
	if css != "" || kind != "dark" {
		t.Errorf("oversize theme = (%q, %q), want fail-soft dark", css, kind)
	}
}
