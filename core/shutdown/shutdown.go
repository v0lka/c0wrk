// Package shutdown holds the hard-teardown-deadline policy shared by the
// desktop shutdown watchdog and the GPU-relaunch handover budget: the
// cumulative component ceilings the default must cover and the mapping from
// the configured shutdown.hardDeadline onto the effective deadline, so the
// handover can never be sized against a deadline the predecessor is not
// actually bounded by. See specs/domains/crash-logging.md and
// specs/domains/webview-gpu-policy.md.
package shutdown

import "time"

// Component ceilings the default deadline must cover CUMULATIVELY — shutdown
// runs sequentially, so the worst case is the SUM of the bounded steps, not
// the largest one:
//
//   - sessionManagerStopBudget: a.app.Shutdown joins the manager's background
//     goroutines and drains both blackboards under ONE shared budget
//     (backend/session/manager.go).
//   - teardownSlack: every remaining step is individually bounded and fast
//     (batcher stop, pending-action drains, judgeWG.Wait, FrontendAPI
//     cleanup, db/sessionLogger close); the slack covers their sum on slow
//     storage.
const (
	sessionManagerStopBudget = 10 * time.Second
	teardownSlack            = 10 * time.Second
)

// cumulativeTeardownCeiling is the cumulative worst case of the sequential
// bounded teardown steps (above): the session-manager stop budget plus the
// slack for the remaining fast steps.
const cumulativeTeardownCeiling = sessionManagerStopBudget + teardownSlack

// defaultShutdownHardDeadline bounds the whole Shutdown teardown when
// shutdown.hardDeadline is unset (0): at least the cumulative worst case of
// the sequential teardown steps (above), resting on the historical 60 s floor —
// normal teardown completes in well under a second, so the deadline only
// fires on a genuinely wedged cancellation path. Sizing it below the
// cumulative worst case would force-exit a legitimate quit mid-stop.
var defaultShutdownHardDeadline = max(cumulativeTeardownCeiling, 60*time.Second)

// EffectiveShutdownDeadline maps the configured shutdown.hardDeadline
// (seconds; 0 = unset) onto the effective teardown deadline — the single
// source shared by the shutdown watchdog and the GPU-relaunch handover
// budget, so the handover can never be sized against a deadline the
// predecessor is not actually bounded by. See specs/domains/webview-gpu-policy.md.
func EffectiveShutdownDeadline(configuredSeconds int) time.Duration {
	if configuredSeconds > 0 {
		return time.Duration(configuredSeconds) * time.Second
	}
	return defaultShutdownHardDeadline
}

// DefaultHardDeadline returns the built-in default teardown deadline used
// when shutdown.hardDeadline is unset; hosts without a configured value fall
// back to it.
func DefaultHardDeadline() time.Duration {
	return defaultShutdownHardDeadline
}
