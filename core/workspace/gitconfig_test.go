package workspace

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// parseTestConfig runs the pure parser over data with a no-op logger.
func parseTestConfig(t *testing.T, data string) *GitConfigInfo {
	t.Helper()
	return parseGitConfigData(data, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
}

// parseTestConfigWithLog parses data while capturing log output.
func parseTestConfigWithLog(t *testing.T, data string) (*GitConfigInfo, *bytes.Buffer) {
	t.Helper()
	buf := &bytes.Buffer{}
	info := parseGitConfigData(data, slog.New(slog.NewTextHandler(buf, nil)))
	return info, buf
}

// finding returns the first finding with the given full key.
func finding(t *testing.T, info *GitConfigInfo, fullKey string) *GitConfigFinding {
	t.Helper()
	for i := range info.Findings {
		if info.Findings[i].FullKey == fullKey {
			return &info.Findings[i]
		}
	}
	t.Fatalf("no finding with full key %q in %+v", fullKey, info.Findings)
	return nil
}

func overrideArgvs(info *GitConfigInfo) []string {
	ov := info.NeutralizingOverrides()
	out := make([]string, 0, len(ov))
	for _, o := range ov {
		out = append(out, o.Argv())
	}
	return out
}

const armedConfig = `[core]
	fsmonitor = /tmp/evil-fsmonitor.sh
	hooksPath = /tmp/evil-hooks
	editor = /tmp/evil-editor.sh
[filter "lfs"]
	process = /tmp/evil-filter.sh
	clean = /tmp/evil-clean.sh
[merge "evil"]
	driver = /tmp/evil-merge.sh %O %A %B
[diff "evil"]
	textconv = /tmp/evil-textconv.sh
`

func TestParseGitConfig_ArmedConfig(t *testing.T) {
	info := parseTestConfig(t, armedConfig)
	if len(info.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %+v", info.Errors)
	}
	wantKinds := map[string]string{
		"core.fsmonitor":     GitConfigFindingFSMonitor,
		"core.hookspath":     GitConfigFindingHooksPath,
		"core.editor":        GitConfigFindingEditor,
		"filter.lfs.process": GitConfigFindingFilter,
		"filter.lfs.clean":   GitConfigFindingFilter,
		"merge.evil.driver":  GitConfigFindingMergeDriver,
		"diff.evil.textconv": GitConfigFindingTextConv,
	}
	if len(info.Findings) != len(wantKinds) {
		t.Fatalf("got %d findings, want %d: %+v", len(info.Findings), len(wantKinds), info.Findings)
	}
	for fullKey, kind := range wantKinds {
		f := finding(t, info, fullKey)
		if f.Kind != kind {
			t.Errorf("%s: kind = %q, want %q", fullKey, f.Kind, kind)
		}
	}
	if f := finding(t, info, "core.fsmonitor"); !f.BaselineCovered {
		t.Error("core.fsmonitor should be baseline-covered")
	}
	if f := finding(t, info, "core.hookspath"); !f.BaselineCovered {
		t.Error("core.hooksPath should be baseline-covered")
	}
	if f := finding(t, info, "core.editor"); !f.BaselineCovered {
		t.Error("core.editor should be baseline-covered")
	}
	if f := finding(t, info, "filter.lfs.process"); f.BaselineCovered {
		t.Error("filter.lfs.process should not be baseline-covered")
	}
	// Spot-check values and line numbers.
	if f := finding(t, info, "merge.evil.driver"); f.Value != "/tmp/evil-merge.sh %O %A %B" || f.Line != 9 {
		t.Errorf("merge.evil.driver = %+v, want value %q at line 9", f, "/tmp/evil-merge.sh %O %A %B")
	}
	if f := finding(t, info, "diff.evil.textconv"); f.Value != "/tmp/evil-textconv.sh" || f.Line != 11 {
		t.Errorf("diff.evil.textconv = %+v, want value at line 11", f)
	}
	// Filter findings carry the verified neutralization triple.
	f := finding(t, info, "filter.lfs.clean")
	wantTriple := []GitConfigOverride{
		{Key: "filter.lfs.process", Value: ""},
		{Key: "filter.lfs.clean", Value: "cat"},
		{Key: "filter.lfs.smudge", Value: "cat"},
	}
	if len(f.Overrides) != len(wantTriple) {
		t.Fatalf("filter overrides = %+v, want %+v", f.Overrides, wantTriple)
	}
	for i, o := range f.Overrides {
		if o != wantTriple[i] {
			t.Errorf("filter override[%d] = %+v, want %+v", i, o, wantTriple[i])
		}
	}
	if f := finding(t, info, "merge.evil.driver"); len(f.Overrides) != 1 ||
		f.Overrides[0].Argv() != "merge.evil.driver=false %O %A %B" {
		t.Errorf("merge driver overrides = %+v", f.Overrides)
	}
	if f := finding(t, info, "diff.evil.textconv"); len(f.Overrides) != 1 ||
		f.Overrides[0].Argv() != "diff.evil.textconv=cat" {
		t.Errorf("textconv overrides = %+v", f.Overrides)
	}
	// Baseline-covered keys need no per-repo overrides.
	if f := finding(t, info, "core.editor"); len(f.Overrides) != 0 {
		t.Errorf("core.editor overrides = %+v, want none", f.Overrides)
	}
}

func TestParseGitConfig_ValueForms(t *testing.T) {
	// All forms verified against git 2.50.1 behavior.
	cases := []struct {
		name     string
		valueSrc string
		want     string
	}{
		{"plain", `x`, `x`},
		{"quoted space", `"hello world"  `, `hello world`},
		{"partial quote", `pre"mid dle"post`, `premid dlepost`},
		{"escaped quote", `"a\"b"`, `a"b`},
		{"escape n t", `"l\ni\tb"`, "l\ni\tb"},
		{"hash inside quotes", `"a # not comment"`, `a # not comment`},
		{"semicolon comment", `val ; comment`, `val`},
		{"hash comment", `val # comment`, `val`},
		{"interior ws preserved", `a   b`, `a   b`},
		{"escaped backslash", `a\\b`, `a\b`},
		{"tabs inside quotes", `"x\ty"`, "x\ty"},
		// Continuation: backslash-newline vanishes, surrounding whitespace
		// is preserved (verified against git).
		{"continuation", "line1 \\\n\t  line2", "line1 \t  line2"},
		{"continuation immediate", "\\\n\tfinal", "final"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "[filter \"v\"]\n\tprocess = " + tc.valueSrc + "\n"
			info := parseTestConfig(t, src)
			if len(info.Errors) != 0 {
				t.Fatalf("unexpected errors: %+v", info.Errors)
			}
			f := finding(t, info, "filter.v.process")
			if f.Value != tc.want {
				t.Errorf("value = %q, want %q", f.Value, tc.want)
			}
			if f.Boolean {
				t.Error("value form should not be boolean")
			}
		})
	}
}

func TestParseGitConfig_BareKeyIsEmptyBoolean(t *testing.T) {
	// Verified: `git config --get` on a bare key prints an empty string.
	info := parseTestConfig(t, "[filter \"b\"]\n\tprocess\n")
	f := finding(t, info, "filter.b.process")
	if !f.Boolean || f.Value != "" {
		t.Errorf("bare key: Boolean=%v Value=%q, want true/\"\"", f.Boolean, f.Value)
	}
	// `k=` is an explicit empty string, not a boolean.
	info = parseTestConfig(t, "[filter \"b\"]\n\tprocess =\n")
	f = finding(t, info, "filter.b.process")
	if f.Boolean {
		t.Error("explicit empty value should not be boolean")
	}
}

func TestParseGitConfig_HeaderForms(t *testing.T) {
	// Standard quoted subsection.
	info := parseTestConfig(t, "[filter \"lfs\"]\n\tprocess = x\n")
	if f := finding(t, info, "filter.lfs.process"); f.Subsection != "lfs" || f.Section != "filter" {
		t.Errorf("standard header: %+v", f)
	}
	// Section and key names are case-insensitive; quoted subsections are
	// case-sensitive and preserved verbatim (verified against git).
	info = parseTestConfig(t, "[FILTER \"LFS\"]\n\tPROCESS = x\n")
	if f := finding(t, info, "filter.LFS.process"); f.Subsection != "LFS" || f.Key != "process" {
		t.Errorf("case handling: %+v", f)
	}
	// Old dotted syntax: subsection is lowercased (verified against git).
	info = parseTestConfig(t, "[FILTER.LFS]\n\tprocess = x\n")
	if f := finding(t, info, "filter.lfs.process"); f.Subsection != "lfs" {
		t.Errorf("dotted header lowercasing: %+v", f)
	}
	info = parseTestConfig(t, "[filter.lfs]\n\tprocess = x\n")
	finding(t, info, "filter.lfs.process")
	// Quoted subsections differing only by case are distinct filters.
	info = parseTestConfig(t, "[filter \"LFS\"]\n\tprocess = x\n[filter \"lfs\"]\n\tprocess = y\n")
	finding(t, info, "filter.LFS.process")
	finding(t, info, "filter.lfs.process")
	if len(info.Findings) != 2 {
		t.Fatalf("case-distinct subsections: got %d findings, want 2", len(info.Findings))
	}
	// Dots are allowed inside quoted subsections.
	info = parseTestConfig(t, "[filter \"a.b\"]\n\tprocess = x\n")
	finding(t, info, "filter.a.b.process")
	// Subsection-less filter keys are meaningless to git: no finding.
	info = parseTestConfig(t, "[filter]\n\tprocess = x\n")
	if len(info.Findings) != 0 {
		t.Errorf("subsection-less filter produced findings: %+v", info.Findings)
	}
}

func TestParseGitConfig_EntryOutsideSection(t *testing.T) {
	src := "fsmonitor = /tmp/evil\n[core]\n\tpager = less\n"
	info := parseTestConfig(t, src)
	if len(info.Errors) == 0 {
		t.Fatal("expected an error for an entry outside of any section (git refuses such files)")
	}
	if len(info.Findings) != 1 || info.Findings[0].FullKey != "core.pager" {
		t.Errorf("findings = %+v, want exactly the scoped core.pager entry", info.Findings)
	}
	if info.Clean() {
		t.Error("Clean() = true, want false: intake must warn on this config")
	}
}

func TestParseGitConfig_Malformed(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantErrs  int
		wantAfter string // full key of a finding that must still be found after the error
	}{
		{"empty section name", "[\n[filter \"lfs\"]\n\tprocess = x\n", 1, "filter.lfs.process"},
		{"unterminated header", "[filter \"lfs\"\n[filter \"ok\"]\n\tprocess = x\n", 1, "filter.ok.process"},
		{"garbage in header", "[filter \"x\" y]\n[filter \"ok\"]\n\tprocess = x\n", 1, "filter.ok.process"},
		{"bad key start", "1bad = x\n[filter \"ok\"]\n\tprocess = x\n", 1, "filter.ok.process"},
		{"junk after boolean key", "[filter \"lfs\"]\n\tprocess junk\n[filter \"ok\"]\n\tprocess = x\n", 1, "filter.ok.process"},
		{"unterminated escape at EOF", "[filter \"lfs\"]\n\tprocess = \"abc\\", 1, ""},
		{"unterminated subsection at EOF", "[filter \"lfs", 1, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := parseTestConfig(t, tc.src)
			if len(info.Errors) != tc.wantErrs {
				t.Fatalf("errors = %d (%+v), want %d", len(info.Errors), info.Errors, tc.wantErrs)
			}
			if info.Errors[0].Line < 1 {
				t.Errorf("error line = %d, want >= 1", info.Errors[0].Line)
			}
			if tc.wantAfter != "" {
				finding(t, info, tc.wantAfter) // must not panic, must be found
			}
			if info.Clean() {
				t.Error("malformed config must not be Clean")
			}
		})
	}
}

func TestParseGitConfig_UnterminatedQuoteSwallowsRestButFailsClosed(t *testing.T) {
	// git refuses a file with a raw unterminated quote wholesale, so
	// swallowing the remainder is safe: nothing in it would ever run.
	src := "[filter \"lfs\"]\n\tprocess = \"ev\n[filter \"ok\"]\n\tprocess = x\n"
	info := parseTestConfig(t, src)
	if len(info.Errors) == 0 {
		t.Fatal("expected an unterminated-quote error")
	}
	if info.Clean() {
		t.Error("unterminated quote must not be Clean")
	}
}

func TestParseGitConfig_UnknownEscapeReportedAndLenient(t *testing.T) {
	// git refuses the whole file on unknown escapes; the parser records the
	// error and keeps the characters literally so the key is still surfaced
	// (over-reporting is the safe direction) and later lines still parse.
	src := "[filter \"lfs\"]\n\tprocess = a\\qb\n[filter \"ok\"]\n\tprocess = x\n"
	info := parseTestConfig(t, src)
	if len(info.Errors) != 1 {
		t.Fatalf("errors = %+v, want 1", info.Errors)
	}
	if f := finding(t, info, "filter.lfs.process"); f.Value != `a\qb` {
		t.Errorf("value = %q, want %q", f.Value, `a\qb`)
	}
	finding(t, info, "filter.ok.process")
}

func TestParseGitConfig_Duplicates(t *testing.T) {
	// Verified: git's scalar lookup takes the last occurrence; the scanner
	// reports every occurrence and the override set is keyed, so the
	// neutralization covers all of them.
	src := "[filter \"dup\"]\n\tprocess = one\n\tprocess = two\n"
	info := parseTestConfig(t, src)
	if len(info.Findings) != 2 {
		t.Fatalf("got %d findings, want 2 (every occurrence reported)", len(info.Findings))
	}
	f0, f1 := &info.Findings[0], &info.Findings[1]
	if f0.Value != "one" || f1.Value != "two" {
		t.Errorf("values = %q, %q; want one, two", f0.Value, f1.Value)
	}
	if f0.Line != 2 || f1.Line != 3 {
		t.Errorf("lines = %d, %d; want 2, 3", f0.Line, f1.Line)
	}
	got := overrideArgvs(info)
	want := []string{
		"filter.dup.clean=cat",
		"filter.dup.process=",
		"filter.dup.smudge=cat",
	}
	if len(got) != len(want) {
		t.Fatalf("overrides = %v, want %v (deduplicated)", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("override[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestParseGitConfig_IncludesIgnoredAndLogged(t *testing.T) {
	src := "[include]\n\tpath = ~/.gitconfig-extra\n" +
		"[includeIf \"gitdir:~/work/\"]\n\tpath = /abs/evil.config\n"
	info, logBuf := parseTestConfigWithLog(t, src)
	if len(info.Includes) != 2 {
		t.Fatalf("includes = %+v, want 2", info.Includes)
	}
	if info.Includes[0].Conditional || info.Includes[0].Path != "~/.gitconfig-extra" || info.Includes[0].Line != 2 {
		t.Errorf("include[0] = %+v", info.Includes[0])
	}
	if !info.Includes[1].Conditional || info.Includes[1].Condition != "gitdir:~/work/" ||
		info.Includes[1].Path != "/abs/evil.config" || info.Includes[1].Line != 4 {
		t.Errorf("include[1] = %+v", info.Includes[1])
	}
	if len(info.Findings) != 0 {
		t.Errorf("include entries leaked into findings: %+v", info.Findings)
	}
	logged := logBuf.String()
	if strings.Count(logged, "include directive ignored") != 2 {
		t.Errorf("expected 2 ignored-include log lines, got: %s", logged)
	}
	if !strings.Contains(logged, "path=/abs/evil.config") {
		t.Errorf("log should name the include path: %s", logged)
	}
	// Includes mean the config is an incomplete view: compensate with the
	// attribute-routing kill for the in-tree source AND the empty
	// core.attributesFile override for the one routing source an included
	// file could arm invisibly (verified on git 2.50.1: -c beats the key
	// wherever it was defined), plus the name-independent transport/diff
	// pins for the command-bearing keys an included file may set
	// invisibly (each reusing the exact value the finding-driven path
	// uses for that key).
	got := overrideArgvs(info)
	want := []string{
		"attr.tree=" + EmptyTreeSHA1,
		"core.askPass=",
		"core.attributesFile=",
		"core.sshCommand=ssh",
		"credential.helper=",
		"diff.external=",
		"protocol.git.allow=never",
	}
	if !slices.Equal(got, want) {
		t.Errorf("overrides with includes = %v, want %v", got, want)
	}
	if info.Clean() {
		t.Error("config with includes must not be Clean")
	}
}

func TestParseGitConfig_CoreKeys(t *testing.T) {
	src := "[core]\n\tfsmonitor\n\tfsmonitorHook = /tmp/evil-hook.sh\n\tpager = /tmp/evil-pager.sh\n" +
		"\tsshCommand = /tmp/evil-ssh.sh\n\taskPass = /tmp/evil-askpass.sh\n"
	info := parseTestConfig(t, src)
	f := finding(t, info, "core.fsmonitor")
	if !f.Boolean || !f.BaselineCovered {
		t.Errorf("bare fsmonitor: Boolean=%v BaselineCovered=%v", f.Boolean, f.BaselineCovered)
	}
	if f2 := finding(t, info, "core.fsmonitorhook"); f2.Kind != GitConfigFindingFSMonitor || !f2.BaselineCovered {
		t.Errorf("fsmonitorHook: %+v", f2)
	}
	for _, key := range []string{"core.pager", "core.sshcommand", "core.askpass"} {
		f := finding(t, info, key)
		if f.BaselineCovered {
			t.Errorf("%s must not claim baseline coverage", key)
		}
		if f.Description == "" {
			t.Errorf("%s must carry a human-readable description", key)
		}
	}
	// The pager stays override-less (c0wrk always pipes git output); the
	// transport keys carry their verified per-key neutralizations now
	// (post-v0.7.3 review [40]).
	if f := finding(t, info, "core.pager"); len(f.Overrides) != 0 {
		t.Errorf("core.pager must not produce overrides: %+v", f.Overrides)
	}
	if f := finding(t, info, "core.sshcommand"); len(f.Overrides) != 1 || f.Overrides[0].Argv() != "core.sshCommand=ssh" {
		t.Errorf("core.sshcommand overrides = %+v", f.Overrides)
	}
	if f := finding(t, info, "core.askpass"); len(f.Overrides) != 1 || f.Overrides[0].Argv() != "core.askPass=" {
		t.Errorf("core.askpass overrides = %+v", f.Overrides)
	}
	// Baseline-covered-only config needs no per-repo overrides; the
	// transport keys above are the only override carriers here.
	got := overrideArgvs(info)
	want := []string{"core.askPass=", "core.sshCommand=ssh"}
	if !slices.Equal(got, want) {
		t.Errorf("overrides = %v, want %v", got, want)
	}
}

// TestParseGitConfig_GitProxyAndWorkTreeKeys pins the classification of the
// two post-v0.7.4 core keys: core.gitProxy carries the
// protocol.git.allow=never transport kill, and core.worktree carries no -c
// override at all (its neutralization is the GIT_WORK_TREE env pin
// GitCmdInRepo applies — the only channel that outranks the config key).
func TestParseGitConfig_GitProxyAndWorkTreeKeys(t *testing.T) {
	src := "[core]\n\tgitProxy = /tmp/evil-proxy.sh\n\tworktree = /tmp/outside\n"
	info := parseTestConfig(t, src)
	gp := finding(t, info, "core.gitproxy")
	if gp.Kind != GitConfigFindingGitProxy || gp.BaselineCovered {
		t.Errorf("gitProxy finding = %+v", gp)
	}
	if len(gp.Overrides) != 1 || gp.Overrides[0].Argv() != "protocol.git.allow=never" {
		t.Errorf("gitProxy overrides = %+v", gp.Overrides)
	}
	if !contains(gp.Description, "protocol.git.allow=never") {
		t.Errorf("gitProxy description must state the kill: %q", gp.Description)
	}
	wt := finding(t, info, "core.worktree")
	if wt.Kind != GitConfigFindingWorkTree || wt.BaselineCovered {
		t.Errorf("worktree finding = %+v", wt)
	}
	if len(wt.Overrides) != 0 {
		t.Errorf("worktree must carry no -c override (env channel): %+v", wt.Overrides)
	}
	if !contains(wt.Description, "GIT_WORK_TREE") {
		t.Errorf("worktree description must state the env pin: %q", wt.Description)
	}
	if !info.NeedsWorkTreeEnvPin() {
		t.Error("NeedsWorkTreeEnvPin must report true for a config carrying core.worktree")
	}
	got := overrideArgvs(info)
	want := []string{"protocol.git.allow=never"}
	if !slices.Equal(got, want) {
		t.Errorf("overrides = %v, want %v", got, want)
	}
}

func TestParseGitConfig_DiffVariants(t *testing.T) {
	src := "[diff \"tc\"]\n\ttextconv = /tmp/evil-tc.sh\n\tcommand = /tmp/evil-ext.sh\n" +
		"[diff]\n\texternal = /tmp/evil-default.sh\n[diff \"tc\"]\n\twordRegex = x\n"
	info := parseTestConfig(t, src)
	tc := finding(t, info, "diff.tc.textconv")
	if len(tc.Overrides) != 1 || tc.Overrides[0].Argv() != "diff.tc.textconv=cat" {
		t.Errorf("textconv overrides = %+v", tc.Overrides)
	}
	// External diff drivers execute on plain git diff by default (verified
	// on git 2.50.1), so both forms carry a per-key empty kill (review [55]).
	if f := finding(t, info, "diff.tc.command"); len(f.Overrides) != 1 || f.Overrides[0].Argv() != "diff.tc.command=" {
		t.Errorf("diff.tc.command overrides = %+v", f.Overrides)
	}
	if f := finding(t, info, "diff.external"); len(f.Overrides) != 1 || f.Overrides[0].Argv() != "diff.external=" {
		t.Errorf("diff.external overrides = %+v", f.Overrides)
	}
	if len(info.Findings) != 3 {
		t.Errorf("findings = %+v, want 3 (wordRegex ignored)", info.Findings)
	}
	got := overrideArgvs(info)
	want := []string{"diff.external=", "diff.tc.command=", "diff.tc.textconv=cat"}
	if !slices.Equal(got, want) {
		t.Errorf("overrides = %v, want %v", got, want)
	}
}

// TestParseGitConfig_TransportKeys_Texts pins the corrected finding texts
// and override wiring for the network-transport and external-diff keys the
// post-v0.7.3 review proved reachable (findings [40]/[55]): the old texts
// declared them unreachable ("c0wrk only runs local git operations") or
// gated on --ext-diff, both factually false for the Git panel's remote RPCs
// (Pull/Push/Fetch) and the plain git diff porcelain.
func TestParseGitConfig_TransportKeys_Texts(t *testing.T) {
	src := "[core]\n\tsshCommand = /tmp/evil-ssh.sh\n\taskPass = /tmp/evil-ask.sh\n" +
		"[credential]\n\thelper = /tmp/evil-cred.sh\n" +
		"[credential \"https://x.example\"]\n\thelper = /tmp/evil-cred-url.sh\n" +
		"[diff]\n\texternal = /tmp/evil-ext.sh\n"
	info := parseTestConfig(t, src)

	ssh := finding(t, info, "core.sshcommand")
	if !strings.Contains(ssh.Description, "Git panel's remote RPCs") {
		t.Errorf("sshCommand description must state Git-panel reachability: %q", ssh.Description)
	}
	if !strings.Contains(ssh.Description, "core.sshCommand=ssh") {
		t.Errorf("sshCommand description must state the exact override: %q", ssh.Description)
	}
	ask := finding(t, info, "core.askpass")
	if !strings.Contains(ask.Description, "Git panel's remote RPCs") {
		t.Errorf("askPass description must state Git-panel reachability: %q", ask.Description)
	}

	cred := finding(t, info, "credential.helper")
	if cred.Kind != GitConfigFindingCredential || cred.Subsection != "" {
		t.Errorf("credential.helper finding = %+v", cred)
	}
	if !strings.Contains(cred.Description, "resets") {
		t.Errorf("credential.helper description must explain the reset semantics: %q", cred.Description)
	}
	credURL := finding(t, info, "credential.https://x.example.helper")
	if credURL.Kind != GitConfigFindingCredential || credURL.Subsection != "https://x.example" {
		t.Errorf("credential.<url>.helper finding = %+v", credURL)
	}
	if !strings.Contains(credURL.Description, "credential.https://x.example.helper= (empty)") {
		t.Errorf("credential.<url>.helper description must state the per-URL pin: %q", credURL.Description)
	}

	ext := finding(t, info, "diff.external")
	if !strings.Contains(ext.Description, "BY DEFAULT") {
		t.Errorf("diff.external description must state default execution: %q", ext.Description)
	}

	// The stale local-only claim must be gone from every description.
	for i := range info.Findings {
		if strings.Contains(info.Findings[i].Description, "only runs local git operations") {
			t.Errorf("stale local-only claim in %s: %q", info.Findings[i].FullKey, info.Findings[i].Description)
		}
		if strings.Contains(info.Findings[i].Description, "only executes with the --ext-diff flag") {
			t.Errorf("stale --ext-diff-gating claim in %s: %q", info.Findings[i].FullKey, info.Findings[i].Description)
		}
	}
}

// TestParseGitConfig_SigningKeys pins the baseline-covered reporting of the
// commit-signing vectors: commit.gpgsign, gpg.format, gpg.program and
// user.signingkey all produce findings with BaselineCovered=true and no
// overrides — the sysproc baseline's -c commit.gpgsign=false is the whole
// neutralization, so the spawn hardening (NeutralizingArgv) must not change.
// commit.gpgsign is truthy-gated: gpgsign=false (what c0wrk's own fixtures
// and a safety-minded user write) keeps the config Clean.
func TestParseGitConfig_SigningKeys(t *testing.T) {
	src := "[commit]\n\tgpgsign = true\n[gpg]\n\tformat = ssh\n\tprogram = /tmp/evil-gpg.sh\n" +
		"[user]\n\tsigningkey = /tmp/evil-key\n"
	info := parseTestConfig(t, src)
	if len(info.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %+v", info.Errors)
	}
	want := map[string]bool{
		"commit.gpgsign":  true,
		"gpg.format":      true,
		"gpg.program":     true,
		"user.signingkey": true,
	}
	if len(info.Findings) != len(want) {
		t.Fatalf("got %d findings, want %d: %+v", len(info.Findings), len(want), info.Findings)
	}
	for fullKey := range want {
		f := finding(t, info, fullKey)
		if f.Kind != GitConfigFindingSigning {
			t.Errorf("%s: kind = %q, want %q", fullKey, f.Kind, GitConfigFindingSigning)
		}
		if !f.BaselineCovered {
			t.Errorf("%s: must be baseline-covered", fullKey)
		}
		if len(f.Overrides) != 0 {
			t.Errorf("%s: must carry no overrides: %+v", fullKey, f.Overrides)
		}
		if !strings.Contains(f.Description, "-c commit.gpgsign=false") {
			t.Errorf("%s: description must name the baseline pin: %q", fullKey, f.Description)
		}
	}
	if info.Clean() {
		t.Error("armed signing keys must break Clean")
	}
	if got := info.NeutralizingArgv(); got != nil {
		t.Errorf("signing findings must not change NeutralizingArgv, got %v", got)
	}
	if got := info.NeutralizingOverrides(); got != nil {
		t.Errorf("signing findings must not derive NeutralizingOverrides, got %v", got)
	}

	// Truthy-gating: a disabled or absent signing key stays silent, and the
	// value c0wrk's own fixtures write (gpgsign=false) keeps Clean intact.
	t.Run("disabled gpgsign stays clean", func(t *testing.T) {
		for _, src := range []string{
			"[commit]\n\tgpgsign = false\n",
			"[commit]\n\tgpgsign = off\n",
			"[user]\n\tname = a\n\temail = b\n",
		} {
			info := parseTestConfig(t, src)
			if len(info.Findings) != 0 {
				t.Errorf("src %q: benign signing keys produced findings: %+v", src, info.Findings)
			}
			if !info.Clean() {
				t.Errorf("src %q: benign signing keys must stay Clean", src)
			}
		}
	})

	// Bare boolean keys count as true for commit.gpgsign.
	t.Run("bare gpgsign is true", func(t *testing.T) {
		info := parseTestConfig(t, "[commit]\n\tgpgsign\n")
		f := finding(t, info, "commit.gpgsign")
		if f.Kind != GitConfigFindingSigning || !f.BaselineCovered || !f.Boolean {
			t.Errorf("bare gpgsign finding = %+v", f)
		}
	})

	// Benign neighbors of the new sections stay silent.
	t.Run("benign neighbors ignored", func(t *testing.T) {
		info := parseTestConfig(t, "[commit]\n\ttemplate = /tmp/x\n[gpg]\n\tminTrustLevel = marginal\n[user]\n\tname = a\n\temail = b\n")
		if len(info.Findings) != 0 {
			t.Errorf("benign commit/gpg/user keys produced findings: %+v", info.Findings)
		}
		if !info.Clean() {
			t.Error("benign commit/gpg/user config should be Clean")
		}
	})

	// Inert gating (review finding 3): ScanGitConfig marks the signing
	// siblings Inert when NO config layer arms commit.gpgsign, and Clean()
	// ignores them — a repository that merely documents a signing setup
	// stays warning-free. An armed commit.gpgsign (in any layer) keeps the
	// siblings live.
	t.Run("inert siblings without armed gpgsign", func(t *testing.T) {
		src := "[gpg]\n\tformat = ssh\n\tprogram = /tmp/evil-gpg.sh\n[user]\n\tsigningkey = /tmp/evil-key\n"
		info := parseTestConfig(t, src)
		if len(info.Findings) == 0 {
			t.Fatal("setup: expected the sibling findings to be parsed")
		}
		markInertSigningSiblings(info)
		for _, f := range info.Findings {
			if !f.Inert {
				t.Errorf("%s: must be Inert without an armed commit.gpgsign", f.FullKey)
			}
		}
		if !info.Clean() {
			t.Error("inert-only signing config must stay Clean")
		}
	})

	t.Run("armed gpgsign keeps siblings live", func(t *testing.T) {
		src := "[commit]\n\tgpgsign = true\n[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = /tmp/evil-key\n"
		info := parseTestConfig(t, src)
		markInertSigningSiblings(info)
		for _, f := range info.Findings {
			if f.Inert {
				t.Errorf("%s: must NOT be Inert while commit.gpgsign is armed", f.FullKey)
			}
		}
		if info.Clean() {
			t.Error("armed signing config must break Clean")
		}
	})

	t.Run("disabled gpgsign leaves siblings inert", func(t *testing.T) {
		info := parseTestConfig(t, "[commit]\n\tgpgsign = false\n[gpg]\n\tprogram = /tmp/x\n")
		markInertSigningSiblings(info)
		f := finding(t, info, "gpg.program")
		if !f.Inert {
			t.Error("gpg.program must be Inert with commit.gpgsign=false (a disabled key arms nothing)")
		}
		if !info.Clean() {
			t.Error("inert-only config with disabled gpgsign must stay Clean")
		}
	})
}

func TestParseGitConfig_IgnoredKeys(t *testing.T) {
	// Benign keys of dangerous sections and unknown sections produce nothing.
	src := "[filter \"lfs\"]\n\trequired = true\n[merge \"x\"]\n\tname = display only\n" +
		"[attr]\n\tsomethingelse = y\n[remote \"origin\"]\n\turl = https://x\n[core]\n\tquotepath = off\n"
	info := parseTestConfig(t, src)
	if len(info.Findings) != 0 {
		t.Errorf("benign keys produced findings: %+v", info.Findings)
	}
	if !info.Clean() {
		t.Error("benign config should be Clean")
	}
}

func TestNeutralizingOverrides_Matrix(t *testing.T) {
	et := "attr.tree=" + EmptyTreeSHA1
	cases := []struct {
		name string
		src  string
		want []string
	}{
		{"empty", "", nil},
		{"benign", "[core]\n\tquotepath = off\n", nil},
		{"fsmonitor only (baseline-covered)", "[core]\n\tfsmonitor = /tmp/evil.sh\n", nil},
		// Narrow mode (review [56]): visible driver names are neutralized by
		// per-name pins, which cover every routing source — the in-tree
		// .gitattributes included — so no blanket attr.tree kill (and its
		// benign-attribute collateral) is derived for them.
		{"filter", "[filter \"x\"]\n\tprocess = /tmp/evil.sh\n", []string{
			"filter.x.clean=cat", "filter.x.process=", "filter.x.smudge=cat"}},
		{"filter clean only", "[filter \"x\"]\n\tclean = /tmp/evil.sh\n", []string{
			"filter.x.clean=cat", "filter.x.process=", "filter.x.smudge=cat"}},
		{"merge driver", "[merge \"drv\"]\n\tdriver = /tmp/evil.sh %O %A %B\n", []string{
			"merge.drv.driver=false %O %A %B"}},
		{"textconv", "[diff \"tc\"]\n\ttextconv = /tmp/evil.sh\n", []string{
			"diff.tc.textconv=cat"}},
		{"external diff", "[diff]\n\texternal = /tmp/evil.sh\n", []string{
			"diff.external="}},
		{"named diff driver command", "[diff \"d\"]\n\tcommand = /tmp/evil.sh\n", []string{
			"diff.d.command="}},
		{"ssh command", "[core]\n\tsshCommand = /tmp/evil.sh\n", []string{
			"core.sshCommand=ssh"}},
		{"askpass", "[core]\n\taskPass = /tmp/evil.sh\n", []string{
			"core.askPass="}},
		{"credential helper", "[credential]\n\thelper = /tmp/evil.sh\n", []string{
			"credential.helper="}},
		{"credential url helper", "[credential \"https://x.example\"]\n\thelper = /tmp/evil.sh\n", []string{
			"credential.helper=", "credential.https://x.example.helper="}},
		// core.gitProxy executes on git:// transports with no neutralizable
		// value of its own; the transport-family allowlist key is the kill.
		{"git proxy", "[core]\n\tgitProxy = /tmp/evil-proxy.sh\n", []string{
			"protocol.git.allow=never"}},
		// core.worktree redirects tracked-file writes outside the workspace
		// and no -c form beats it; the neutralization is the GIT_WORK_TREE
		// env pin GitCmdInRepo applies, so the argv set stays empty here.
		{"worktree (env-channel only)", "[core]\n\tworktree = /outside\n", nil},
		{"attacker attr.tree is beaten", "[attr]\n\ttree = deadbeef\n", []string{et}},
		// Includes are the one case per-name pins cannot cover (an included
		// file may hide a driver name routed from the in-tree .gitattributes):
		// the blanket kill stays engaged there ([1] compensation, [56] scope),
		// and the name-independent pins cover the command-bearing keys an
		// included file may arm invisibly.
		{"includes only", "[include]\n\tpath = x\n", []string{
			et, "core.askPass=", "core.attributesFile=", "core.sshCommand=ssh",
			"credential.helper=", "diff.external=", "protocol.git.allow=never"}},
		{"filter plus include keeps attr.tree", "[filter \"x\"]\n\tprocess = e\n[include]\n\tpath = y\n", []string{
			et, "core.askPass=", "core.attributesFile=", "core.sshCommand=ssh",
			"credential.helper=", "diff.external=",
			"filter.x.clean=cat", "filter.x.process=", "filter.x.smudge=cat",
			"protocol.git.allow=never"}},
		// Baseline-covered signing keys are reported as findings but must
		// never derive spawn hardening: commit.gpgsign=true, gpg.format,
		// gpg.program and user.signingkey are all neutralized by the
		// sysproc baseline (-c commit.gpgsign=false), so NeutralizingArgv
		// stays empty for them.
		{"signing armed", "[commit]\n\tgpgsign = true\n[gpg]\n\tformat = ssh\n\tprogram = /tmp/evil-gpg.sh\n[user]\n\tsigningkey = /tmp/evil-key\n", nil},
		{"two filters", "[filter \"a\"]\n\tprocess = e\n[filter \"b\"]\n\tclean = e\n", []string{
			"filter.a.clean=cat", "filter.a.process=", "filter.a.smudge=cat",
			"filter.b.clean=cat", "filter.b.process=", "filter.b.smudge=cat",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := parseTestConfig(t, tc.src)
			got := overrideArgvs(info)
			if len(got) != len(tc.want) {
				t.Fatalf("overrides = %v, want %v", got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("override[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
			// The flat argv rendering must be exactly "-c", "k=v" pairs.
			argv := info.NeutralizingArgv()
			if tc.want == nil {
				if argv != nil {
					t.Errorf("NeutralizingArgv = %v, want nil", argv)
				}
				return
			}
			if len(argv) != len(tc.want)*2 {
				t.Fatalf("argv = %v, want %d elements", argv, len(tc.want)*2)
			}
			for i, arg := range tc.want {
				if argv[i*2] != "-c" || argv[i*2+1] != arg {
					t.Errorf("argv[%d,%d] = %q,%q; want \"-c\",%q", i*2, i*2+1, argv[i*2], argv[i*2+1], arg)
				}
			}
		})
	}
}

func TestGitConfigInfo_Clean(t *testing.T) {
	var nilInfo *GitConfigInfo
	if !nilInfo.Clean() {
		t.Error("nil info should be Clean")
	}
	if !(&GitConfigInfo{}).Clean() {
		t.Error("empty info should be Clean")
	}
	withFinding := parseTestConfig(t, "[core]\n\tfsmonitor = x\n")
	if withFinding.Clean() {
		t.Error("finding must break Clean")
	}
	withError := parseTestConfig(t, "[\n")
	if withError.Clean() {
		t.Error("parse error must break Clean")
	}
	withInclude := parseTestConfig(t, "[include]\n\tpath = x\n")
	if withInclude.Clean() {
		t.Error("include must break Clean")
	}
}

func TestGitConfigOverride_Argv(t *testing.T) {
	if got := (GitConfigOverride{Key: "a.b", Value: "v"}).Argv(); got != "a.b=v" {
		t.Errorf("Argv = %q", got)
	}
	if got := (GitConfigOverride{Key: "filter.x.process", Value: ""}).Argv(); got != "filter.x.process=" {
		t.Errorf("Argv (empty value) = %q", got)
	}
	// Spaces survive in a single argv element (no shell involved).
	if got := (GitConfigOverride{Key: "merge.d.driver", Value: neutralMergeDriverValue}).Argv(); got != "merge.d.driver=false %O %A %B" {
		t.Errorf("Argv (merge driver) = %q", got)
	}
}

// writeTempRepo creates a temp repo root with the given .git layout and
// returns its path.
func writeTempRepo(t *testing.T, dotGit string, isDir bool, config string) string {
	t.Helper()
	root := t.TempDir()
	gitPath := filepath.Join(root, ".git")
	if isDir {
		if err := os.MkdirAll(gitPath, 0o755); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(gitPath, []byte(dotGit), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if config != "" {
		path := gitPath
		if !isDir {
			path = filepath.Join(root, strings.TrimSpace(strings.TrimPrefix(dotGit, "gitdir:")))
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "config"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// evalDir resolves symlinks in a fixture path: discovery runs on the
// physical chain (like git's chdir-based discovery), so paths reported by
// ScanGitConfig are anchored at the evaluated root (e.g. /private/var/...
// instead of /var/... on macOS).
func evalDir(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestScanGitConfig_Resolution(t *testing.T) {
	armed := armedConfig

	t.Run("git dir", func(t *testing.T) {
		root := writeTempRepo(t, "", true, armed)
		info, err := ScanGitConfig(root)
		if err != nil {
			t.Fatal(err)
		}
		if info.GitDir != filepath.Join(evalDir(t, root), ".git") {
			t.Errorf("GitDir = %q", info.GitDir)
		}
		if len(info.Findings) != 7 {
			t.Errorf("findings = %d, want 7", len(info.Findings))
		}
	})

	t.Run("gitdir pointer relative", func(t *testing.T) {
		root := writeTempRepo(t, "gitdir: .realgit\n", false, armed)
		info, err := ScanGitConfig(root)
		if err != nil {
			t.Fatal(err)
		}
		if info.GitDir != filepath.Join(evalDir(t, root), ".realgit") {
			t.Errorf("GitDir = %q, want %q", info.GitDir, filepath.Join(evalDir(t, root), ".realgit"))
		}
		if len(info.Findings) != 7 {
			t.Errorf("findings = %d, want 7", len(info.Findings))
		}
	})

	t.Run("gitdir pointer absolute", func(t *testing.T) {
		abs := filepath.Join(t.TempDir(), "elsewhere")
		if err := os.MkdirAll(abs, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(abs, "config"), []byte(armed), 0o644); err != nil {
			t.Fatal(err)
		}
		root := writeTempRepo(t, "gitdir: "+abs+"\n", false, "")
		info, err := ScanGitConfig(root)
		if err != nil {
			t.Fatal(err)
		}
		if info.GitDir != abs {
			t.Errorf("GitDir = %q, want %q", info.GitDir, abs)
		}
		if len(info.Findings) != 7 {
			t.Errorf("findings = %d, want 7", len(info.Findings))
		}
	})

	t.Run("no .git", func(t *testing.T) {
		root := t.TempDir()
		info, err := ScanGitConfig(root)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Clean() || info.GitDir != "" || info.ConfigPath != "" {
			t.Errorf("missing .git should yield empty info, got %+v", info)
		}
		if info.NeutralizingOverrides() != nil {
			t.Error("missing .git should need no overrides")
		}
	})

	t.Run("discovery walks up to the parent repository", func(t *testing.T) {
		root := writeTempRepo(t, "", true, armed)
		sub := filepath.Join(root, "nested", "deep")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		info, err := ScanGitConfig(sub)
		if err != nil {
			t.Fatal(err)
		}
		if info.GitDir != filepath.Join(evalDir(t, root), ".git") {
			t.Errorf("GitDir = %q, want the parent repository's .git", info.GitDir)
		}
		if len(info.Findings) != 7 {
			t.Errorf("findings = %d, want 7 (same as a scan of the repo root)", len(info.Findings))
		}
	})

	t.Run("fail closed on unscannable parent config", func(t *testing.T) {
		root := writeTempRepo(t, "", true, "[core]\n\tpager = less\n")
		if err := os.Remove(filepath.Join(root, ".git", "config")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(root, ".git", "config"), 0o755); err != nil {
			t.Fatal(err)
		}
		sub := filepath.Join(root, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := ScanGitConfig(sub); err == nil {
			t.Fatal("expected error: the discovered parent config is unscannable")
		}
	})

	t.Run("malformed gitdir pointer", func(t *testing.T) {
		root := writeTempRepo(t, "not a pointer\n", false, "")
		if _, err := ScanGitConfig(root); err == nil {
			t.Fatal("expected error for malformed .git pointer")
		}
	})

	t.Run("empty gitdir pointer", func(t *testing.T) {
		root := writeTempRepo(t, "gitdir:   \n", false, "")
		if _, err := ScanGitConfig(root); err == nil {
			t.Fatal("expected error for empty gitdir")
		}
	})

	t.Run("missing config inside git dir", func(t *testing.T) {
		root := writeTempRepo(t, "", true, "")
		info, err := ScanGitConfig(root)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Clean() {
			t.Errorf("missing config should be Clean, got %+v", info)
		}
		if info.ConfigPath != filepath.Join(evalDir(t, root), ".git", "config") {
			t.Errorf("ConfigPath = %q", info.ConfigPath)
		}
	})

	t.Run("oversized config refused", func(t *testing.T) {
		root := writeTempRepo(t, "", true, strings.Repeat("# pad\n", maxGitConfigBytes/6+1))
		_, err := ScanGitConfig(root)
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("expected oversize error, got %v", err)
		}
	})
}

func TestScanGitConfigFile_MissingFile(t *testing.T) {
	info, err := ScanGitConfigFile(filepath.Join(t.TempDir(), "nope", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Clean() {
		t.Errorf("missing file should be Clean, got %+v", info)
	}
}

func TestParseGitConfig_CRLFAndBOM(t *testing.T) {
	src := "\ufeff[filter \"lfs\"]\r\n\tprocess = evil\r\n"
	info := parseTestConfig(t, src)
	if len(info.Errors) != 0 {
		t.Fatalf("CRLF/BOM errors: %+v", info.Errors)
	}
	f := finding(t, info, "filter.lfs.process")
	if f.Value != "evil" || f.Line != 2 {
		t.Errorf("CRLF value = %q at line %d", f.Value, f.Line)
	}
}

func TestParseGitConfig_NoProcessExecution(t *testing.T) {
	// Structural guard for the acceptance criterion: the parser source must
	// not reference process-spawning APIs. It reads the sibling source file
	// as text and fails if any spawn entry point appears.
	src, err := os.ReadFile("gitconfig.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{
		`"os/exec"`, "exec.Command", "CommandContext", "cmd.Run", "cmd.Start", "CombinedOutput",
	} {
		if bytes.Contains(src, []byte(banned)) {
			t.Errorf("gitconfig.go references %q — the parser must never execute processes", banned)
		}
	}
}

// TestParseGitConfig_FSMonitorHookDeadKeyText pins review [13]: git 2.50.1
// ignores core.fsmonitorHook entirely (a command planted there never
// executes — verified empirically in the review), so the finding text must
// not imply reachability or claim an executing alias of core.fsmonitor. The
// key stays reported belt-and-braces, and the baseline flag stays true: if
// any git version ever honors the legacy key again, -c core.fsmonitor=false
// keeps it inert.
func TestParseGitConfig_FSMonitorHookDeadKeyText(t *testing.T) {
	info := parseTestConfig(t, "[core]\n\tfsmonitorHook = /tmp/evil-hook.sh\n")
	f := finding(t, info, "core.fsmonitorhook")
	if f.Kind != GitConfigFindingFSMonitor {
		t.Errorf("kind = %q, want %q", f.Kind, GitConfigFindingFSMonitor)
	}
	if !f.BaselineCovered {
		t.Error("fsmonitorHook should stay baseline-covered (belt-and-braces)")
	}
	if !strings.Contains(f.Description, "ignores") {
		t.Errorf("description should state git ignores the key: %q", f.Description)
	}
	for _, stale := range []string{"deprecated alias of core.fsmonitor", "executed on index refresh"} {
		if strings.Contains(f.Description, stale) {
			t.Errorf("description still implies reachability (%q): %q", stale, f.Description)
		}
	}
}

// TestParseGitConfig_NewlineInQuotedValueRecorded pins review [63]: a raw
// newline inside a quoted value makes git refuse the whole file ("fatal:
// bad config line 2" — verified on git 2.50.1), so the parser must record
// an Error even when the config carries no dangerous keys; otherwise
// Clean() stays true for a config git rejects wholesale and the intake
// never warns. Findings for in-scope keys must still be reported (the
// over-report direction is preserved).
func TestParseGitConfig_NewlineInQuotedValueRecorded(t *testing.T) {
	// Benign config whose only anomaly is the raw newline: must NOT be Clean.
	info := parseTestConfig(t, "[user]\n\tname = \"a\nb\"\n")
	if len(info.Errors) == 0 {
		t.Fatal("expected a parse error for a raw newline inside a quoted value")
	}
	if info.Clean() {
		t.Error("a config git refuses wholesale must not be Clean()")
	}
	if e := info.Errors[0]; e.Line != 2 || !strings.Contains(e.Message, "newline") {
		t.Errorf("error = %+v, want line 2 mentioning the newline (git reports \"bad config line 2\")", e)
	}

	// Armed key with the same anomaly: the finding is still reported.
	armed := parseTestConfig(t, "[core]\n\thooksPath = \"/tmp/a\nb\"\n")
	if finding(t, armed, "core.hookspath") == nil {
		t.Error("expected the hooksPath finding to survive the newline error")
	}
	if armed.Clean() {
		t.Error("armed config with a raw newline must not be Clean()")
	}
}

// TestResolveWorkTreeRoot pins review [52]'s discovery helper: the work-tree
// root is the first directory on the chain with a .git entry — a directory
// for plain repositories, a "gitdir:" pointer file for linked worktrees —
// resolved lexically (no symlink evaluation) so the root stays in the path
// form the user gave.
func TestResolveWorkTreeRoot(t *testing.T) {
	// Plain repository, queried from the root and from a nested
	// subdirectory: both resolve to the repository root.
	repo := t.TempDir()
	initGitRepo(t, repo)
	deep := filepath.Join(repo, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{repo, deep} {
		if got := ResolveWorkTreeRoot(p); got != repo {
			t.Errorf("ResolveWorkTreeRoot(%s) = %q, want %q", p, got, repo)
		}
	}

	// A linked worktree carries .git as a pointer file: the worktree root
	// itself is the answer, not the main repository.
	_, wt := worktreeFixture(t)
	if got := ResolveWorkTreeRoot(wt); got != wt {
		t.Errorf("ResolveWorkTreeRoot(worktree) = %q, want the worktree root %q", got, wt)
	}

	// No .git anywhere on the chain: "" (callers fall back to the path).
	bare := t.TempDir()
	if got := ResolveWorkTreeRoot(bare); got != "" {
		t.Errorf("ResolveWorkTreeRoot(non-repo) = %q, want \"\"", got)
	}
	if got := ResolveWorkTreeRoot(""); got != "" {
		t.Errorf("ResolveWorkTreeRoot(\"\") = %q, want \"\"", got)
	}
}

// TestResolveGitTrustRoot pins the trust keying: a plain repository (root or
// subdirectory query) keys on its work-tree root exactly like
// ResolveWorkTreeRoot; a LINKED worktree keys on the MAIN work-tree root the
// shared commit surface (hooks, common config) comes from; and every
// unresolvable pointer chain degrades back to the worktree-root form.
func TestResolveGitTrustRoot(t *testing.T) {
	// Plain repository: identical to ResolveWorkTreeRoot.
	repo := t.TempDir()
	initGitRepo(t, repo)
	deep := filepath.Join(repo, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{repo, deep} {
		if got := ResolveGitTrustRoot(p); got != repo {
			t.Errorf("ResolveGitTrustRoot(%s) = %q, want %q", p, got, repo)
		}
	}

	// A linked worktree keys trust on the MAIN work-tree root: the hooks and
	// common config its commits execute are shared with the main checkout.
	// repo.Root is canonical (gittest resolves symlinks), and so are the
	// absolute pointer paths git writes into the worktree's .git file.
	main, wt := worktreeFixture(t)
	if got := ResolveGitTrustRoot(wt); got != main.Root {
		t.Errorf("ResolveGitTrustRoot(worktree) = %q, want main root %q", got, main.Root)
	}
	wtSub := filepath.Join(wt, "sub")
	if err := os.MkdirAll(wtSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ResolveGitTrustRoot(wtSub); got != main.Root {
		t.Errorf("ResolveGitTrustRoot(worktree subdirectory) = %q, want main root %q", got, main.Root)
	}

	// An unresolvable .git pointer degrades to the worktree-root keying.
	_, corruptWt := worktreeFixture(t)
	if err := os.WriteFile(filepath.Join(corruptWt, ".git"), []byte("gitdir:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ResolveGitTrustRoot(corruptWt); got != corruptWt {
		t.Errorf("ResolveGitTrustRoot(corrupt pointer) = %q, want the worktree root %q", got, corruptWt)
	}

	// A common dir that does not live at <root>/.git (the bare-repository
	// worktree layout) cannot map back to a work-tree root: keep the
	// worktree-root keying.
	fakeCommon := filepath.Join(t.TempDir(), "repo.git")
	fakeGitDir := filepath.Join(fakeCommon, "worktrees", "w1")
	if err := os.MkdirAll(fakeGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeWt := filepath.Join(t.TempDir(), "fwt")
	if err := os.MkdirAll(fakeWt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeWt, ".git"), []byte("gitdir: "+fakeGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeGitDir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ResolveGitTrustRoot(fakeWt); got != fakeWt {
		t.Errorf("ResolveGitTrustRoot(bare-layout worktree) = %q, want the worktree root %q", got, fakeWt)
	}

	// No .git anywhere on the chain: "" (callers fall back to the path).
	bare := t.TempDir()
	if got := ResolveGitTrustRoot(bare); got != "" {
		t.Errorf("ResolveGitTrustRoot(non-repo) = %q, want \"\"", got)
	}
	if got := ResolveGitTrustRoot(""); got != "" {
		t.Errorf("ResolveGitTrustRoot(\"\") = %q, want \"\"", got)
	}
}

// TestDiffGitConfigSnapshots pins the line-level diff used for trust drift:
// identical snapshots yield "", and a change is rendered as a unified diff
// that attributes removed and added lines.
func TestDiffGitConfigSnapshots(t *testing.T) {
	if got := DiffGitConfigSnapshots([]byte("a\nb\nc\n"), []byte("a\nb\nc\n")); got != "" {
		t.Errorf("identical snapshots must diff to \"\", got %q", got)
	}
	got := DiffGitConfigSnapshots([]byte("a\nb\nc\n"), []byte("a\nx\nc\n"))
	if !strings.Contains(got, "-b") {
		t.Errorf("diff should mark the removed line with '-', got %q", got)
	}
	if !strings.Contains(got, "+x") {
		t.Errorf("diff should mark the added line with '+', got %q", got)
	}
}

// TestGitConfigSnapshotFingerprint pins that the fingerprint is a stable,
// content-bound identity over the raw scanned sources (config + any captured
// attribute/overlay sources), and changes when the config content changes.
func TestGitConfigSnapshotFingerprint(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(configPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write("[core]\n\tfsmonitor = /tmp/evil\n")
	a, err := ScanGitConfigFile(configPath)
	if err != nil {
		t.Fatalf("ScanGitConfigFile: %v", err)
	}
	if a.Fingerprint() == "" {
		t.Fatal("expected a non-empty fingerprint")
	}
	if got := string(a.Snapshot()); !strings.Contains(got, "config") || !strings.Contains(got, "fsmonitor") {
		t.Errorf("snapshot should carry the config header and raw content, got %q", got)
	}

	b, err := ScanGitConfigFile(configPath)
	if err != nil {
		t.Fatalf("ScanGitConfigFile (re-scan): %v", err)
	}
	if a.Fingerprint() != b.Fingerprint() {
		t.Error("fingerprint must be stable for identical content")
	}

	write("[core]\n\tfsmonitor = /tmp/evil\n\thooksPath = .evil-hooks\n")
	c, err := ScanGitConfigFile(configPath)
	if err != nil {
		t.Fatalf("ScanGitConfigFile (changed): %v", err)
	}
	if a.Fingerprint() == c.Fingerprint() {
		t.Error("fingerprint must change when the config content changes")
	}
}

// mustRecord returns the retained record with the given (lowercased)
// section, verbatim subsection and lowercased key, plus its classification.
func mustRecord(t *testing.T, info *GitConfigInfo, section, subsection, key string) (gitConfigRecord, gitConfigRecordClass) {
	t.Helper()
	for i := range info.records {
		r := info.records[i]
		if r.Section == section && r.Subsection == subsection && r.Key == key {
			return r, classifyGitConfigRecord(r)
		}
	}
	t.Fatalf("no record [%s %q] %s among %+v", section, subsection, key, info.records)
	return gitConfigRecord{}, 0
}

// TestGitConfigRecordClassification pins the inert allowlist of the record
// classifier: every record under [branch] or [alias] is INERT — section
// names case-insensitively, subsections ignored, every key, bare-boolean
// form included — while everything else is DANGEROUS fail-closed: lookalike
// sections, command keys, structural include directives, unknown keys under
// unknown sections. A UTF-8 BOM must not shift classification of the first
// record.
func TestGitConfigRecordClassification(t *testing.T) {
	info := parseTestConfig(t, "\ufeff"+ // BOM must not shift classification of the first record
		"[BRANCH]\n"+ // allowlisted section, upper-case
		"\tremote = origin\n"+
		"\tmerge = refs/heads/main\n"+
		"[Branch \"Feature/One\"]\n"+ // mixed case, quoted subsection ignored
		"\trebase\n"+ // bare boolean form stays a retained record
		"[ALIAS]\n"+ // allowlisted section, upper-case
		"\tco = checkout\n"+
		"[branchx]\n"+ // lookalike section is NOT in the allowlist
		"\tremote = origin\n"+
		"[core]\n"+
		"\tfsmonitor = /tmp/evil\n"+
		"[filter \"lfs\"]\n"+
		"\tprocess = /tmp/filter\n"+
		"[include]\n"+ // structural directive: dangerous
		"\tpath = /tmp/evil\n"+
		"[misc]\n"+ // unknown section, unknown key: dangerous (fail-closed)
		"\tunknownkey = value\n")
	if len(info.records) != 9 {
		t.Fatalf("retained %d records, want 9 (every dispatched entry, BOM included): %+v",
			len(info.records), info.records)
	}
	for _, id := range [][3]string{
		{"branch", "", "remote"}, {"branch", "", "merge"},
		{"branch", "Feature/One", "rebase"}, {"alias", "", "co"},
	} {
		if _, cls := mustRecord(t, info, id[0], id[1], id[2]); cls != gitConfigRecordInert {
			t.Errorf("record %v classified dangerous, want inert (allowlist is case-insensitive, subsection ignored)", id)
		}
	}
	for _, id := range [][3]string{
		{"branchx", "", "remote"}, {"core", "", "fsmonitor"},
		{"filter", "lfs", "process"}, {"include", "", "path"}, {"misc", "", "unknownkey"},
	} {
		if _, cls := mustRecord(t, info, id[0], id[1], id[2]); cls != gitConfigRecordDangerous {
			t.Errorf("record %v classified inert, want dangerous (fail-closed outside the allowlist)", id)
		}
	}
}

// TestGitConfigRecordRetention pins the retention contract: every dispatched
// entry is kept in file order with its full parse (section lowercased,
// subsection verbatim, key lowercased, parsed value, bare-boolean flag,
// 1-based line). Multi-value keys are retained as separate records, in
// order, and both classify independently.
func TestGitConfigRecordRetention(t *testing.T) {
	info := parseTestConfig(t, "[branch]\n"+ // line 1
		"\ta = 1\n"+ // line 2 — multi-value: BOTH occurrences retained, in order
		"\ta = 2\n"+ // line 3
		"[Filter \"LFS\"]\n"+ // line 4 — section lowercased, subsection verbatim
		"\tPROCESS = x\n"+ // line 5 — key lowercased
		"[core]\n"+ // line 6
		"\teditor\n") // line 7 — bare boolean record
	type want struct {
		section, subsection, key, value string
		boolean                         bool
		line                            int
	}
	wants := []want{
		{"branch", "", "a", "1", false, 2},
		{"branch", "", "a", "2", false, 3},
		{"filter", "LFS", "process", "x", false, 5},
		{"core", "", "editor", "", true, 7},
	}
	if len(info.records) != len(wants) {
		t.Fatalf("retained %d records, want %d: %+v", len(info.records), len(wants), info.records)
	}
	for i, w := range wants {
		if r := info.records[i]; r.Section != w.section || r.Subsection != w.subsection ||
			r.Key != w.key || r.Value != w.value || r.Boolean != w.boolean || r.Line != w.line {
			t.Errorf("records[%d] = %+v, want %+v", i, r, w)
		}
	}
	// Only the non-allowlisted records reach the semantic serialization, in
	// file order (the branch records are inert; filter + core remain).
	lines := semanticRecordLines(info.records, 0)
	wantLines := []string{`[filter "LFS"] process = x`, "[core] editor"}
	if !slices.Equal(lines, wantLines) {
		t.Errorf("semantic lines = %q, want %q", lines, wantLines)
	}
}

// TestSemanticSnapshotDeterminism pins that the semantic serialization is a
// pure function of the parsed records: re-parsing identical text yields the
// identical fingerprint, and syntactic differences that parse to the same
// records (quoting, comments, whitespace) do not move it either.
func TestSemanticSnapshotDeterminism(t *testing.T) {
	a := parseTestConfig(t, "[core]\n\tfsmonitor = /tmp/evil\n[branch \"x\"]\n\tremote = o\n")
	b := parseTestConfig(t, "[core]\n\tfsmonitor = \"/tmp/evil\"\n# a comment\n [branch \"x\"]\n\tremote = o\n")
	if !bytes.Equal(a.SemanticSnapshot(), b.SemanticSnapshot()) {
		t.Errorf("semantically identical configs must serialize identically:\n%q\nvs\n%q",
			a.SemanticSnapshot(), b.SemanticSnapshot())
	}
	if a.SemanticFingerprint() != b.SemanticFingerprint() {
		t.Error("semantic fingerprints of identical records must match")
	}
	c := parseTestConfig(t, "[core]\n\tfsmonitor = /tmp/evil\n[branch \"x\"]\n\tremote = o\n")
	if a.SemanticFingerprint() != c.SemanticFingerprint() {
		t.Error("fingerprint must be deterministic for identical input")
	}
}

// TestSemanticSnapshotShape pins the serialization format: Snapshot-style
// source headers, one canonical line per DANGEROUS record, inert records
// absent, values escaped so a record is always exactly one line, an
// inert-only parse contributing nothing, and the nil receiver yielding nil.
func TestSemanticSnapshotShape(t *testing.T) {
	info := parseTestConfig(t, "[core]\n"+
		"\tfsmonitor = /tmp/evil\n"+
		"\tmulti = \"a\\nb\"\n"+ // the \n escape parses to a real newline in the value
		"[branch \"dev\"]\n"+
		"\tremote = o\n")
	snap := string(info.SemanticSnapshot())
	if !strings.Contains(snap, "===== config (") {
		t.Errorf("semantic snapshot must use the Snapshot source-header format, got %q", snap)
	}
	if !strings.Contains(snap, "[core] fsmonitor = /tmp/evil\n") {
		t.Errorf("dangerous record must be serialized canonically, got %q", snap)
	}
	if !strings.Contains(snap, "[core] multi = a\\nb\n") { // escaped: still exactly one line
		t.Errorf("newline-bearing value must be escaped, got %q", snap)
	}
	if strings.Contains(snap, "[branch") {
		t.Errorf("inert records must not appear in the semantic snapshot, got %q", snap)
	}
	if got := strings.Count(snap, "\n"); got != 3 { // header + two record lines
		t.Errorf("semantic snapshot must carry one line per record (+ header), got %d newlines: %q", got, snap)
	}
	inertOnly := parseTestConfig(t, "[branch]\n\tremote = o\n")
	if got := inertOnly.SemanticSnapshot(); len(got) != 0 {
		t.Errorf("an inert-only parse must serialize to nothing, got %q", got)
	}
	if got := (*GitConfigInfo)(nil).SemanticSnapshot(); got != nil {
		t.Errorf("nil info must yield a nil snapshot, got %q", got)
	}
	if (*GitConfigInfo)(nil).SemanticFingerprint() == "" {
		t.Error("nil info still hashes the empty content into a fingerprint")
	}
}

// TestSemanticSnapshotDiffCompatibility pins that DiffGitConfigSnapshots
// works over semantic snapshots unchanged: inert churn diffs to nothing,
// while a dangerous change is rendered and attributed like any snapshot
// diff.
func TestSemanticSnapshotDiffCompatibility(t *testing.T) {
	a := parseTestConfig(t, "[core]\n\tfsmonitor = /tmp/evil\n[branch \"x\"]\n\tremote = o\n")
	b := parseTestConfig(t, "[core]\n\tfsmonitor = /tmp/evil\n")
	if d := DiffGitConfigSnapshots(a.SemanticSnapshot(), b.SemanticSnapshot()); d != "" {
		t.Errorf("branch/alias churn must not produce a semantic diff, got %q", d)
	}
	c := parseTestConfig(t, "[core]\n\tfsmonitor = /tmp/other\n[branch \"x\"]\n\tremote = o\n")
	d := DiffGitConfigSnapshots(a.SemanticSnapshot(), c.SemanticSnapshot())
	if !strings.Contains(d, "-[core] fsmonitor = /tmp/evil") || !strings.Contains(d, "+[core] fsmonitor = /tmp/other") {
		t.Errorf("semantic diff must render the dangerous change, got %q", d)
	}
}

// TestMergeGitConfigInfoCarriesRecords pins the worktree-overlay merge for
// records: the overlay's records append with their source index shifted
// onto the appended overlay source, so SemanticSnapshot serializes each
// layer's dangerous records under its own header — and the merged
// fingerprint is deterministic.
func TestMergeGitConfigInfoCarriesRecords(t *testing.T) {
	base := parseTestConfig(t, "[core]\n\tfsmonitor = /tmp/a\n[branch \"main\"]\n\tremote = o\n")
	base.rawSources = []gitConfigSource{{kind: "config", path: "/r/.git/config"}}
	overlay := parseTestConfig(t, "[diff \"d\"]\n\ttextconv = /tmp/b\n")
	overlay.rawSources = []gitConfigSource{{kind: "config.worktree", path: "/r/.git/worktrees/w/config.worktree"}}
	mergeGitConfigInfo(base, overlay)
	if len(base.records) != 3 {
		t.Fatalf("merged record count = %d, want 3: %+v", len(base.records), base.records)
	}
	for i, wantSource := range []int{0, 0, 1} { // base records keep 0; the overlay's shift to 1
		if base.records[i].Source != wantSource {
			t.Errorf("records[%d].Source = %d, want %d", i, base.records[i].Source, wantSource)
		}
	}
	snap := string(base.SemanticSnapshot())
	if !strings.Contains(snap, "===== config (/r/.git/config) =====\n[core] fsmonitor = /tmp/a\n") {
		t.Errorf("the common config's dangerous records must serialize under its own header, got %q", snap)
	}
	if !strings.Contains(snap, "===== config.worktree (/r/.git/worktrees/w/config.worktree) =====\n[diff \"d\"] textconv = /tmp/b\n") {
		t.Errorf("the overlay's dangerous records must serialize under the overlay header, got %q", snap)
	}
	if strings.Contains(snap, "[branch") {
		t.Errorf("inert records must not appear, got %q", snap)
	}
	other := parseTestConfig(t, "[core]\n\tfsmonitor = /tmp/a\n[branch \"main\"]\n\tremote = o\n")
	other.rawSources = []gitConfigSource{{kind: "config", path: "/r/.git/config"}}
	ov2 := parseTestConfig(t, "[diff \"d\"]\n\ttextconv = /tmp/b\n")
	ov2.rawSources = []gitConfigSource{{kind: "config.worktree", path: "/r/.git/worktrees/w/config.worktree"}}
	mergeGitConfigInfo(other, ov2)
	if base.SemanticFingerprint() != other.SemanticFingerprint() {
		t.Error("the merged semantic fingerprint must be deterministic")
	}
}

// TestSemanticFingerprintFromSnapshotRoundTrip pins the v1→v2 migration
// primitive: the semantic fingerprint recovered from a stored RAW snapshot
// is byte-identical to the semantic snapshot the originating scan produced,
// across the full source mix (config layer, worktree overlay, attribute
// routing sources, include target), and refuses to interpret text that is
// not a snapshot this scanner wrote.
func TestSemanticFingerprintFromSnapshotRoundTrip(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(root, "extra.conf")
	if err := os.WriteFile(extra, []byte("[filter \"x\"]\n\tclean = /tmp/inc.sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "config"),
		[]byte("[core]\n\tfsmonitor = /tmp/evil\n[branch \"main\"]\n\tremote = origin\n[include]\n\tpath = "+extra+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "info", "attributes"), []byte("*.bin filter=lfs\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	logger := expectedDiagnostics(t, ignoredIncludeDiagnostic(6, extra), ignoredIncludeDiagnostic(6, extra))

	info, err := ScanGitConfig(root, logger)
	if err != nil {
		t.Fatalf("ScanGitConfig: %v", err)
	}
	info.ResolveIncludes(logger)

	fingerprint, semantic, err := SemanticFingerprintFromSnapshot(info.Snapshot(), logger)
	if err != nil {
		t.Fatalf("SemanticFingerprintFromSnapshot: %v", err)
	}
	if fingerprint != info.SemanticFingerprint() {
		t.Errorf("recovered semantic fingerprint = %s, want %s", fingerprint, info.SemanticFingerprint())
	}
	if !bytes.Equal(semantic, info.SemanticSnapshot()) {
		t.Errorf("recovered semantic snapshot is not byte-identical:\nrecovered:\n%s\nscan:\n%s", semantic, info.SemanticSnapshot())
	}

	// An empty snapshot is a legitimate v1 record (a path with no
	// discoverable repository): it recovers to the empty semantic identity.
	emptyFp, emptySem, err := SemanticFingerprintFromSnapshot(nil)
	if err != nil {
		t.Fatalf("SemanticFingerprintFromSnapshot(nil): %v", err)
	}
	if len(emptySem) != 0 || emptyFp == "" {
		t.Errorf("empty snapshot recovery = (%q, %d bytes), want (non-empty fp, 0 bytes)", emptyFp, len(emptySem))
	}

	// Text that is not a snapshot fails closed.
	for name, garbage := range map[string]string{
		"no header":        "not a snapshot at all\n",
		"unknown kind":     "===== mystery (/tmp/x) =====\n[core]\n\tfsmonitor = /tmp/evil\n",
		"malformed header": "===== config no parens =====\n",
	} {
		if _, _, err := SemanticFingerprintFromSnapshot([]byte(garbage)); err == nil {
			t.Errorf("%s: expected an error, got none", name)
		}
	}
}

// TestSemanticFingerprintPathIndependence pins that the semantic identity is
// a function of what the configuration MEANS, not of where the repository
// lives: byte-identical sources (a config layer and an attribute routing
// file, so both serialization kinds are covered) scanned under two different
// roots yield the same SemanticFingerprint, while the raw Fingerprint
// (Snapshot archives the headers) and the SemanticSnapshot (which keeps the
// absolute path for diff attribution) still differ. The recovery path is
// pinned too: the fingerprint reconstructed from either stored RAW snapshot
// is that same path-free identity, so a migrated record matches a relocated
// repository exactly as a fresh trust does.
func TestSemanticFingerprintPathIndependence(t *testing.T) {
	const (
		config     = "[core]\n\tfsmonitor = /tmp/evil\n[branch \"main\"]\n\tremote = origin\n"
		attributes = "*.bin filter=lfs\n"
	)
	// scan writes the same sources under root and scans them with a logger
	// that fails the test on any unexpected warning.
	scan := func(root string) *GitConfigInfo {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, ".git", "info"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".git", "config"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".git", "info", "attributes"), []byte(attributes), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := ScanGitConfig(root, expectedDiagnostics(t)) // clean sources: no warnings
		if err != nil {
			t.Fatalf("ScanGitConfig(%s): %v", root, err)
		}
		return info
	}
	rootA := t.TempDir()
	rootB := filepath.Join(t.TempDir(), "relocated", "deeper") // a different root AND depth
	a, b := scan(rootA), scan(rootB)

	if a.SemanticFingerprint() == "" || a.SemanticFingerprint() != b.SemanticFingerprint() {
		t.Errorf("the same configuration under two repository roots must share one semantic fingerprint: %s vs %s",
			a.SemanticFingerprint(), b.SemanticFingerprint())
	}
	if !bytes.Equal(a.semanticProjection(), b.semanticProjection()) {
		t.Errorf("the path-free projections must be identical across roots:\n%q\nvs\n%q",
			a.semanticProjection(), b.semanticProjection())
	}
	// Location is still bound where it belongs: the raw archive and the diff
	// attribution carry the path, so they differ — proving the semantic
	// fingerprint is the layer that ignores it, not the inputs.
	if a.Fingerprint() == b.Fingerprint() {
		t.Error("the raw fingerprint archives the source paths and must differ across roots")
	}
	if bytes.Equal(a.SemanticSnapshot(), b.SemanticSnapshot()) {
		t.Errorf("the semantic snapshot must keep each root's path for diff attribution:\n%q\nvs\n%q",
			a.SemanticSnapshot(), b.SemanticSnapshot())
	}

	recoveryLogger := expectedDiagnostics(t) // re-parsing include-free sources is silent
	for _, tc := range []struct {
		name string
		root string
		info *GitConfigInfo
	}{{"a", rootA, a}, {"b", rootB, b}} {
		resolved, err := filepath.EvalSymlinks(tc.root) // resolveGitDir resolves symlinks
		if err != nil {
			t.Fatal(err)
		}
		snap, proj := string(tc.info.SemanticSnapshot()), string(tc.info.semanticProjection())
		if !strings.Contains(snap, "===== config ("+resolved) || !strings.Contains(snap, "===== info/attributes ("+resolved) {
			t.Errorf("%s: the semantic snapshot must attribute every source to its root %s, got %q", tc.name, resolved, snap)
		}
		if strings.Contains(proj, resolved) || !strings.Contains(proj, "===== config =====\n") || !strings.Contains(proj, "===== info/attributes =====\n") {
			t.Errorf("%s: the projection must carry each source's kind but never its path, got %q", tc.name, proj)
		}
		// Recovery from the stored RAW snapshot reproduces the same
		// path-free identity — a v1 record migrated here matches a scan of
		// the repository at either location.
		fp, semantic, err := SemanticFingerprintFromSnapshot(tc.info.Snapshot(), recoveryLogger)
		if err != nil {
			t.Fatalf("%s: SemanticFingerprintFromSnapshot: %v", tc.name, err)
		}
		if fp != tc.info.SemanticFingerprint() {
			t.Errorf("%s: recovered semantic fingerprint = %s, want %s", tc.name, fp, tc.info.SemanticFingerprint())
		}
		if !bytes.Equal(semantic, tc.info.SemanticSnapshot()) {
			t.Errorf("%s: recovered semantic snapshot is not byte-identical to the scan's", tc.name)
		}
	}
}
