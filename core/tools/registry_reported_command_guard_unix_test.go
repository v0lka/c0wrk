//go:build !windows

package tools

import (
	"context"
	"encoding/json"
	"testing"

	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// reportedCommand is the exact command a user reported as being needlessly
// escalated: a c0wrk-side binding bug must not smear a safety reason onto the
// whole call. It is included verbatim so the regression this guards is
// reproducible from the report alone. (Under the flowsh ≥ 0.8.1 contract the
// unresolvable $PKGS expansions land the call on the intended non-canonical
// C6 ⊤ — see the first table row.)
const reportedCommand = `cd /Users/vkochetkov/Repositories/c0wrk && PKGS=$(go list ./... | grep -v node_modules) && echo "$PKGS" | wc -l && time go test -race -run=^$ -count=1 $PKGS 2>&1 | tail -40`

// reportedCommandWorkspace is the repository root the reported command cds
// into. Driving the judge with THIS directory as the session root makes the
// command's absolute `cd` target in-root BY CONSTRUCTION (the session root and
// the token are the same string, so IsWithinRoot is true independently of the
// host filesystem) — the guard is about the substitution flattening, not about
// whether this particular checkout happens to exist.
const reportedCommandWorkspace = "/Users/vkochetkov/Repositories/c0wrk"

// TestShellJudgeAndSymlinkGate_ReportedCommandStaysClean is the user-visible
// guard for the binding fix, updated to the flowsh ≥ 0.8.1 contract (adopted
// by the deterministic shell judge): the reported command's $PKGS package-list
// substitutions are statically unresolvable effect targets, so the REAL fl1nt
// bash judge (builtins.NewBashExecTool, driven with the flowsh analysis
// attached exactly as the registry's Execute path does — see
// AttachShellAnalysis) now lands the whole call on the hard NON-canonical C6 ⊤
// — the analyzer's intended unbounded-target verdict, not a c0wrk binding
// regression. What the guard still pins: the escalation must be exactly that
// intended C6 (never a smeared canonical reason such as blacklist or a scope
// violation, which would mean the binding machinery itself broke), and the
// host registry's symlink gate (ToolRegistry.symlinkHardReason) must stay
// silent. The negative controls below still escalate: an approved binding
// must lower nothing that was ever dangerous.
//
// Table-driven and driven against the real builtins (not prose copies in
// mocks), mirroring registry_canonical_reasons_unix_test.go and the bash-judge
// cases in registry_bashexec_unix_test.go. The canonical-reason tests are left
// untouched.
//
// Under the flowsh contract a clean judge outcome is an EXPLICIT ALLOW
// (ShellJudgeOutcome returns the analysis's verdict; the empty zero outcome
// only appears when no analysis is attached). Reads of SYSTEM paths
// (/etc/passwd) no longer escalate — only writes to them do (C3) — and the
// old in-judge unresolvable-token stage is gone (unbounded shapes land on the
// non-canonical C6 instead); the soft scope question survives as C8 for
// non-system out-of-root effects.
func TestShellJudgeAndSymlinkGate_ReportedCommandStaysClean(t *testing.T) {
	bashTool, err := builtins.NewBashExecTool([]string{`rm\s+-rf\s+/`})
	if err != nil {
		t.Fatalf("NewBashExecTool() error = %v", err)
	}

	// The session root is the directory the reported command targets, so its
	// `cd /Users/.../c0wrk` argument resolves in-root and contributes no
	// containment escalation; only the substitution's assessment is under test.
	baseCtx := sdktools.WithWorkspacePath(context.Background(), reportedCommandWorkspace)

	tests := []struct {
		name string
		// command is the shell command fed to the real bash judge.
		command string
		// wantReasonCode is the exact JudgeReasonCode the bash judge must
		// attach; "" means the judge must return an explicit allow (Allow
		// true, no Reason, no ReasonCode) so nothing forces a confirmation.
		wantReasonCode sdktools.JudgeReasonCode
		// wantSeverity is the severity paired with wantReasonCode.
		wantSeverity sdktools.JudgeSeverity
		// wantSymlinkCode is the code the registry symlink gate must attach;
		// "" means the gate must stay silent.
		wantSymlinkCode sdktools.JudgeReasonCode
	}{
		{
			// flowsh ≥ 0.8.1: the $PKGS/"$PKGS" package-list expansions are
			// statically unresolvable effect targets, so the substitution no
			// longer bounds the call and the judge attaches the hard
			// NON-canonical C6 ⊤ by contract — the intended analyzer verdict,
			// not a c0wrk binding bug (the rows below still prove the
			// machinery lowers nothing dangerous). Under SmartApprove=false
			// this re-introduces the confirmation prompt the original report
			// complained about, now owned by flowsh's unbounded-target
			// doctrine (see the silent-corpus baseline_snapshot.json comment
			// regenerated in the same change).
			name:            "reported package-test command: judge lands C6 on the flowsh ≥0.8.1 unbounded-target contract, symlink gate stays silent",
			command:         reportedCommand,
			wantReasonCode:  sdktools.ReasonCodeCommandUnboundedAnalysis,
			wantSeverity:    sdktools.JudgeSeverityHard,
			wantSymlinkCode: "",
		},
		{
			name:            "blacklisted inner command stays a canonical hard block",
			command:         `X=$(rm -rf /); echo $X`,
			wantReasonCode:  sdktools.ReasonCodeCommandBlacklist,
			wantSeverity:    sdktools.JudgeSeverityHard,
			wantSymlinkCode: "",
		},
		{
			name:            "out-of-root inner read stays a soft scope escalation",
			command:         `X=$(cat /opt/external/notes.txt); echo $X`,
			wantReasonCode:  sdktools.ReasonCodeOutsideSessionRoots,
			wantSeverity:    sdktools.JudgeSeveritySoft,
			wantSymlinkCode: "",
		},
		{
			name:           "unresolvable inner binding: judge assesses it, symlink walk stays silent",
			command:        `X=$(read D < cfg; echo $D); echo $X`,
			wantReasonCode: "",
			wantSeverity:   sdktools.JudgeSeverityHard, // zero value; unused for allow rows
			// The symlink walk is a pure literal-path extractor: dynamic
			// constructs ($D/$X) are deliberately not assessed there — the
			// deterministic flowsh analysis owns them on this same call.
			wantSymlinkCode: "",
		},
		{
			name:           "bare command substitution: judge assesses it clean, symlink walk stays silent",
			command:        `cat $(echo x)`,
			wantReasonCode: "",
			wantSeverity:   sdktools.JudgeSeverityHard,
			// A bare (argument-position) substitution carries no literal path,
			// so the literal-path walk has nothing to say; flowsh covers the
			// dynamic construct.
			wantSymlinkCode: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, err := json.Marshal(map[string]string{"command": tt.command})
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}

			// Production posture: the analysis is computed for this exact
			// input and attached before the judge runs (Execute →
			// AttachShellAnalysis → judgeToolCall).
			analysis, aErr := sdktools.AnalyzeShellCommandForJudge(baseCtx, "bash_exec", input)
			if aErr != nil {
				t.Fatalf("AnalyzeShellCommandForJudge(%q): %v", tt.command, aErr)
			}
			ctx := sdktools.WithShellAnalysis(baseCtx, analysis, nil)

			outcome := bashTool.Judge(ctx, input)
			if outcome.ReasonCode != tt.wantReasonCode {
				t.Errorf("bash Judge ReasonCode = %q, want %q (reason: %q)", outcome.ReasonCode, tt.wantReasonCode, outcome.Reason)
			}
			if outcome.Severity != tt.wantSeverity {
				t.Errorf("bash Judge Severity = %v, want %v (reason: %q)", outcome.Severity, tt.wantSeverity, outcome.Reason)
			}
			if tt.wantReasonCode == "" {
				// Explicit allow: no Reason, no ReasonCode — SmartApprove=false
				// has no hard safety backstop to force a confirmation on.
				if !outcome.Allow {
					t.Errorf("bash Judge outcome = %+v, want an explicit allow (no escalation)", outcome)
				}
				if outcome.Reason != "" {
					t.Errorf("bash Judge Reason = %q, want empty for a clean command", outcome.Reason)
				}
			} else if outcome.Reason == "" {
				t.Errorf("bash Judge attached code %q with empty prose; an escalation must carry a reason", outcome.ReasonCode)
			}

			registry := NewToolRegistry()
			symlinkReason, symlinkCode := registry.symlinkHardReason(ctx, "bash_exec", bashTool, input)
			if symlinkCode != tt.wantSymlinkCode {
				t.Errorf("symlinkHardReason() code = %q, want %q (reason: %q)", symlinkCode, tt.wantSymlinkCode, symlinkReason)
			}
			if tt.wantSymlinkCode == "" && symlinkReason != "" {
				t.Errorf("symlinkHardReason() reason = %q, want empty (no symlink escalation)", symlinkReason)
			}
			if tt.wantSymlinkCode != "" && symlinkReason == "" {
				t.Errorf("symlinkHardReason() attached code %q with empty prose; an escalation must carry a reason", symlinkCode)
			}
		})
	}
}
