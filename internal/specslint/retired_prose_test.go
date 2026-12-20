package specslint

// Guard against retired-subsystem prose in the living tree.
//
// ADR-163 removed the embedded local model in full. The removal was driven by
// identifier grep, and prose that named the feature without its identifiers
// survived in specs, UI copy, code comments and contributor docs: a domain
// spec still prescribed a transport layering the builder no longer installs,
// a Settings hint still advertised surfaces that cannot appear, and comments
// still cited the void ADRs as if they governed the experimental switch. The
// project treats specs/ as the contract, so a stale sentence is a defect even
// when every identifier is gone.
//
// This guard fails the suite on any retired identifier, config key, UI phrase
// or void ADR citation outside the places that legitimately carry history:
// the decision records, the changelog, the security revision table, the
// research tree, the development docs, the review record, the migration file
// itself and the legacy mirror the loader still decodes. A new reference to
// the retired subsystem in living prose must either be reworded or land here
// as an explicit, justified exception — never slip through silently.
//
// See adr_numbering_test.go for the ADR numbering guard that shares this
// package.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// retiredProsePatterns are the tokens that left the tree with the embedded
// local model (ADR-163): the `embedded_llm:` config key and every Go/TS
// identifier spelled from it — in either spelling, the snake_case key and
// the CamelCase family (`EmbeddedLLM`, `SyncEmbeddedLLM`,
// `EmbeddedLLMSettings`, `embeddedLLMSync`), the ensure-loaded transport
// (hyphenated, underscored or CamelCase), the UI phrases that described the
// model and its warm-up, the deleted progress row, the deleted
// `OrchestratorBuilder.ServiceModelPin` method (the advisory gates' backend
// seam — a living spec bullet still named it after the removal), and the
// ADRs ADR-163 voided (066/067/068/073/092/107/111/112 — the records stay
// as history, but nothing living may cite them as governing).
//
// The two names the removal left ALIVE are carved out of the scan, not out of
// the pattern: `LegacyEmbeddedLLM` (the loader's yaml-only mirror) and
// `migrateLegacyEmbeddedLLM` (the migration) are living scaffolding that
// carry the retired words in their identifiers by design — legacyAnchorRe
// names exactly them, and retiredHits masks them before matching. Every
// other spelling of the family did leave the tree, so a living line still
// carrying one is stale.

// identifierFamilyWhat names the pattern for the retired config key and every
// identifier spelled from it. The mask self-check looks that pattern up by
// this description, never by slice position — a reorder of
// retiredProsePatterns must not repoint the check.
const identifierFamilyWhat = "the retired embedded_llm config key / identifier family"

var retiredProsePatterns = []retiredPattern{
	{re: regexp.MustCompile(`(?i)embedded_?llm`), what: identifierFamilyWhat},
	{re: regexp.MustCompile(`(?i)ensure[-_]?loaded`), what: "the retired ensure-loaded transport"},
	{re: regexp.MustCompile(`(?i)embedded (local )?model`), what: "the retired embedded local model"},
	{re: regexp.MustCompile(`(?i)embedded warm`), what: "the retired embedded warm-up"},
	{re: regexp.MustCompile(`EmbeddedProgressRow`), what: "the deleted EmbeddedProgressRow component"},
	{re: regexp.MustCompile(`ServiceModelPin`), what: "the deleted OrchestratorBuilder.ServiceModelPin method"},
	{re: regexp.MustCompile(`\bADR-(066|067|068|073|092|107|111|112)\b`), what: "an ADR voided by ADR-163"},
}

type retiredPattern struct {
	re   *regexp.Regexp
	what string
}

// proseScannedExtensions are the text formats living prose is written in:
// code and its comments, specs and docs, config examples and the UI copy.
var proseScannedExtensions = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".mjs": true,
	".cjs": true, ".md": true, ".yaml": true, ".yml": true, ".json": true,
	".css": true, ".html": true, ".txt": true, ".sh": true, ".toml": true,
}

// proseScannedNames are extension-less files that carry prose.
var proseScannedNames = map[string]bool{"Makefile": true}

// proseSkippedDirs are generated or vendored trees with no authored prose.
var proseSkippedDirs = map[string]bool{
	".git": true, "node_modules": true, "wailsjs": true, "dist": true,
	".cache": true, "build": true,
}

// proseSkippedFiles are lockfiles whose JSON carries no prose.
var proseSkippedFiles = map[string]bool{"package-lock.json": true}

// proseHistoricalPrefixes carry the retired subsystem as HISTORY and are
// allowed wholesale: the decision records, the ADR index, the changelog, the
// security revision table, the research tree, the development docs and the
// review record that motivated this guard.
var proseHistoricalPrefixes = []string{
	"specs/decisions/",
	"research/",
	"docs/development/",
}

// proseHistoricalFiles are the single files allowed wholesale.
var proseHistoricalFiles = map[string]bool{
	"specs/INDEX.md": true,
	"CHANGELOG.md":   true,
	"SECURITY.md":    true,
	"code-review.md": true,
	"backend/config/embedded_llm_migration.go":      true,
	"backend/config/embedded_llm_migration_test.go": true,
}

// proseLegacyAnchoredFiles may carry retired tokens ONLY on a comment line
// attached to a legacy-migration anchor (the loader's yaml-only mirror of the
// retired section or the migration call). Everything else in them is living
// prose.
var proseLegacyAnchoredFiles = map[string]bool{"backend/config/config.go": true}

// legacyAnchorRe matches the two lines a legacy comment block may be attached
// to — and, by naming the two living legacy-migration identifiers, doubles as
// the mask retiredHits strips from every line before pattern matching: these
// names stayed with the migration, so their presence alone is never stale.
var legacyAnchorRe = regexp.MustCompile(`LegacyEmbeddedLLM|migrateLegacyEmbeddedLLM`)

// legacyMask replaces a living legacy-migration identifier during the scan.
// It spells none of the retired tokens, so a line is flagged only by what
// remains beside the living name.
const legacyMask = "legacyMirror"

// guardSourcePath is this file — its own pattern list is the one place the
// retired tokens are written down deliberately in living code.
const guardSourcePath = "internal/specslint/retired_prose_test.go"

// TestRetiredEmbeddedProse fails on any retired token in living prose outside
// the historical records, the migration file and the legacy mirror.
func TestRetiredEmbeddedProse(t *testing.T) {
	offenders, err := findRetiredProse(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("retired embedded-LLM prose in living files (ADR-163) — reword to the post-removal truth, or add a justified exception in %s:\n%s",
			guardSourcePath, strings.Join(offenders, "\n"))
	}
}

// TestRetiredEmbeddedProse_DetectsPlantedOffender runs the guard over a
// synthetic tree so every branch of the allowlist is proven by behaviour: a
// planted offender in living prose fails — a CamelCase identifier from the
// retired family in a scanned path and the deleted ServiceModelPin method in
// a Go file included — the historical records and the migration file absorb
// the same token, a config.go comment attached to the legacy anchor is
// tolerated while an unattached one fails, the two living legacy-migration
// names are tolerated wherever they appear while a retired token beside them
// still fails, and generated or binary files are never read.
func TestRetiredEmbeddedProse_DetectsPlantedOffender(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"README.md": "Run the embedded local model from Settings.\n",
		"specs/decisions/066-embedded-llm-runtime.md": "The embedded local model (ADR-067).\n",
		"specs/INDEX.md": "- ADR-068 — the embedded local model\n",
		"CHANGELOG.md":   "- removed the ensure-loaded gate\n",
		"backend/config/embedded_llm_migration.go": "package config // embedded_llm mirror\n",
		"core/model_overrides.go":                  "func (b *OrchestratorBuilder) ServiceModelPin(kind string) {}\n",
		"backend/config/config.go": strings.Join([]string{
			"package config",
			"",
			"// LegacyEmbeddedLLM mirrors the retired embedded_llm section",
			"// (the embedded local model left the app).",
			"type T struct { LegacyEmbeddedLLM *int }",
			"",
			"// Stale: the ensure-loaded gate sits above the pin.",
			"func f() {}",
			"",
			"// The one-shot drop itself is migrateLegacyEmbeddedLLM — a living name,",
			"// tolerated wherever it appears because the scaffolding stayed.",
			"func g() { _ = cfg.LegacyEmbeddedLLM }",
		}, "\n"),
		"docs/guide.md": "The LegacyEmbeddedLLM mirror is decoded at load before validate.\nStale: the embedded_llm section is still honoured.\n",
		"frontend/src/stores/embeddedLLMStore.ts": "export const embeddedLLMSync = new EmbeddedLLMSettings()\n",
		"node_modules/pkg/index.ts":               "export const embeddedLLM = 1\n",
		"frontend/dist/assets/index.js":           "embedded_llm\n",
		"docs/guide.txt":                          "binary\x00embedded local model\n",
		"docs/package-lock.json":                  "{\"embedded_llm\": 1}\n",
		"Makefile":                                "# ensure-loaded\n",
	}
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	offenders, err := findRetiredProse(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Makefile:1",
		"README.md:1",
		"backend/config/config.go:7",
		"core/model_overrides.go:1",
		"docs/guide.md:2",
		"frontend/src/stores/embeddedLLMStore.ts:1",
	}
	if len(offenders) != len(want) {
		t.Fatalf("offenders =\n%s\nwant exactly %d (the planted living-prose hits)", strings.Join(offenders, "\n"), len(want))
	}
	for i, prefix := range want {
		if !strings.HasPrefix(offenders[i], prefix) {
			t.Errorf("offender %d = %q, want it at %s", i, offenders[i], prefix)
		}
	}
}

// findRetiredProse walks root and reports every retired token in living prose,
// as "path:line: what:\n\ttext" entries in walk order.
func findRetiredProse(root string) ([]string, error) {
	var offenders []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && proseSkippedDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if rel == guardSourcePath || !proseScanned(d.Name()) {
			return nil
		}
		if proseHistoricalFiles[rel] || hasAnyPrefix(rel, proseHistoricalPrefixes) {
			return nil
		}
		hits, err := retiredHits(path)
		if err != nil {
			return err
		}
		for _, hit := range hits {
			if proseLegacyAnchoredFiles[rel] && hit.legacyAnchored {
				continue
			}
			offenders = append(offenders, fmt.Sprintf("%s:%d: %s:\n\t%s", rel, hit.line, hit.what, hit.text))
		}
		return nil
	})
	return offenders, err
}

// TestRetiredEmbeddedProse_PatternsDetectTheirTokens proves the guard is not
// vacuous: every pattern flags each sentence carrying one of its tokens —
// ONE spelling per sample, so a gap in one spelling cannot hide behind a
// second on the same line — and ignores clean sentences written in the same
// register.
func TestRetiredEmbeddedProse_PatternsDetectTheirTokens(t *testing.T) {
	cases := map[string]struct {
		samples []string
		cleans  []string
	}{
		"the retired embedded_llm config key / identifier family": {
			samples: []string{
				"decodes the legacy `embedded_llm:` section",
				"the EmbeddedLLMSettings block left with SyncEmbeddedLLM",
				"the embeddedLLMSync helper",
			},
			cleans: []string{
				"The loader drops the legacy section behind one warning",
				"an OpenAI-compatible provider on LM Studio",
			},
		},
		"the retired ensure-loaded transport": {
			samples: []string{
				"sits beneath the EnsureLoadedTransport",
				"the ensure-loaded gate",
				"the ensure_loaded flag",
			},
			cleans: []string{"sits on top of the TLS pin"},
		},
		"the retired embedded local model": {
			samples: []string{"the embedded local model's Settings block"},
			cleans:  []string{"a self-hosted server configured as an ordinary provider"},
		},
		"the retired embedded warm-up": {
			samples: []string{"refuses before the embedded warm-up"},
			cleans:  []string{"refuses before any answer lookup"},
		},
		"the deleted EmbeddedProgressRow component": {
			samples: []string{"same posture as EmbeddedProgressRow"},
			cleans:  []string{"pulse instead of a lying percentage"},
		},
		"the deleted OrchestratorBuilder.ServiceModelPin method": {
			samples: []string{"the same resolution exposed via `OrchestratorBuilder.ServiceModelPin`"},
			cleans:  []string{"the per-purpose service-model pins resolve once per build"},
		},
		"an ADR voided by ADR-163": {
			samples: []string{"a frontend-only gate (ADR-068) — see also ADR-066, ADR-067, ADR-073, ADR-092, ADR-107, ADR-111, ADR-112"},
			cleans:  []string{"the switch's scope (ADR-163, ADR-044)"},
		},
	}
	for _, p := range retiredProsePatterns {
		tc, ok := cases[p.what]
		if !ok || len(tc.samples) == 0 || len(tc.cleans) == 0 {
			t.Fatalf("pattern %q has no detection sample — add one so the guard stays provably live", p.what)
		}
		for _, sample := range tc.samples {
			if !p.re.MatchString(sample) {
				t.Errorf("pattern %q does not flag its own sample %q", p.what, sample)
			}
		}
		for _, clean := range tc.cleans {
			if p.re.MatchString(clean) {
				t.Errorf("pattern %q flags the clean sentence %q", p.what, clean)
			}
		}
	}
	// The model phrase covers both spellings the removal left behind.
	modelPhrase := regexp.MustCompile(`(?i)embedded (local )?model`)
	if !modelPhrase.MatchString("the embedded model's model-picker entries") {
		t.Error("the model phrase does not flag the bare `embedded model` spelling")
	}
	// The living legacy-migration names alone are not retired tokens: masked,
	// the line flags under NONE of the patterns — while the same names beside
	// a retired token still do (the planted-offender test proves the second
	// half over a real tree). The unmasked line is flagged by the identifier
	// family, so the mask — not a blind pattern — is what makes the difference.
	const legacyLine = "The LegacyEmbeddedLLM mirror is decoded at load"
	if !identifierFamilyPattern(t).MatchString(legacyLine) {
		t.Fatal("the identifier-family pattern does not flag the unmasked legacy line; the mask self-check would be vacuous")
	}
	masked := legacyAnchorRe.ReplaceAllString(legacyLine, legacyMask)
	for _, p := range retiredProsePatterns {
		if p.re.MatchString(masked) {
			t.Errorf("pattern %q flags the masked legacy line %q; legacyMask must not spell a retired token", p.what, masked)
		}
	}
	// A four-digit ADR number must not be read as the void three-digit one.
	if regexp.MustCompile(`\bADR-(066|067|068|073|092|107|111|112)\b`).MatchString("ADR-1110") {
		t.Error("void-ADR pattern flags ADR-1110; the citation must be anchored to exactly three digits")
	}
}

// identifierFamilyPattern returns the embedded_llm identifier-family pattern
// by its description, so the mask self-check never depends on the slice
// position a reorder would silently change.
func identifierFamilyPattern(t *testing.T) *regexp.Regexp {
	t.Helper()
	for _, p := range retiredProsePatterns {
		if p.what == identifierFamilyWhat {
			return p.re
		}
	}
	t.Fatalf("no retired pattern is described as %q", identifierFamilyWhat)
	return nil
}

// TestRetiredEmbeddedProse_RejectsOversizedLine pins the scan's error path: a
// line past the 4 MiB cap must fail the walk with an error that wraps the
// scanner's too-long error and names the file — never a silently truncated
// scan that could hide an offender on that line.
func TestRetiredEmbeddedProse_RejectsOversizedLine(t *testing.T) {
	root := t.TempDir()
	var content bytes.Buffer
	content.WriteString("clean first line\n")
	content.WriteString(strings.Repeat("a", 4*1024*1024+64))
	content.WriteString("\n")
	if err := os.WriteFile(filepath.Join(root, "oversized.md"), content.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	offenders, err := findRetiredProse(root)
	if err == nil {
		t.Fatalf("findRetiredProse returned %d offenders and no error for a line past the 4 MiB cap; the scan must fail loudly", len(offenders))
	}
	if !errors.Is(err, bufio.ErrTooLong) {
		t.Errorf("error = %v, want it to wrap bufio.ErrTooLong", err)
	}
	if !strings.Contains(err.Error(), "scan ") || !strings.Contains(err.Error(), "oversized.md") {
		t.Errorf("error = %q, want it to name the scan and the file", err)
	}
}

type proseHit struct {
	line           int
	text           string
	what           string
	legacyAnchored bool
}

// retiredHits reads one file and reports every line a retired pattern matches,
// with whether the line is a legacy-migration comment (the loader's mirror
// doc block or the migration call-site comment — the block must END at a line
// naming the mirror or the call, or be that line itself). The two living
// legacy-migration identifiers are masked first, so only a retired token
// BESIDE them (the `embedded_llm:` yaml tag, the migration file's name) can
// flag such a line — which is exactly what the anchor then tolerates.
func retiredHits(path string) ([]proseHit, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if isBinary(data) {
		return nil, nil
	}
	lines, err := splitLines(data)
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", path, err)
	}
	var hits []proseHit
	for i, text := range lines {
		masked := legacyAnchorRe.ReplaceAllString(text, legacyMask)
		for _, p := range retiredProsePatterns {
			if p.re.MatchString(masked) {
				hits = append(hits, proseHit{
					line:           i + 1,
					text:           strings.TrimSpace(text),
					what:           p.what,
					legacyAnchored: legacyAnchored(lines, i),
				})
				break
			}
		}
	}
	return hits, nil
}

// legacyAnchored reports whether lines[idx] belongs to a `//` comment run that
// ends at a legacy-migration anchor line, or is such a line itself.
func legacyAnchored(lines []string, idx int) bool {
	if legacyAnchorRe.MatchString(lines[idx]) {
		return true
	}
	if !isCommentLine(lines[idx]) {
		return false
	}
	end := idx
	for end < len(lines) && isCommentLine(lines[end]) {
		end++
	}
	return end < len(lines) && legacyAnchorRe.MatchString(lines[end])
}

func isCommentLine(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "//")
}

func proseScanned(name string) bool {
	if proseSkippedFiles[name] {
		return false
	}
	return proseScannedExtensions[strings.ToLower(filepath.Ext(name))] || proseScannedNames[name]
}

func hasAnyPrefix(rel string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(rel, p) {
			return true
		}
	}
	return false
}

// splitLines splits data into scanner lines. A line longer than the 4 MiB
// cap is reported as an error rather than silently truncating the scan.
func splitLines(data []byte) ([]string, error) {
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return lines, nil
}

func isBinary(data []byte) bool {
	probe := data
	if len(probe) > 8192 {
		probe = probe[:8192]
	}
	return bytes.IndexByte(probe, 0) >= 0
}
