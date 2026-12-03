package executor

import "log/slog"

// Log returns the executor's configured logger. Exported seam for the
// subagent package's panic guard (the executor-internal unexported spelling
// stays the in-package convention) — c0wrk fork addition, see ADR-142.
func (e *Executor) Log() *slog.Logger { return e.log() }
