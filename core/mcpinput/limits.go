// Package mcpinput owns the numeric bounds of the modern-era MCP
// server-initiated channels shared across the layer boundary — the MRTR
// elicitation channel (mcp.mrtr, SEP-2322 multi round-trip) and the
// asynchronous task budget (mcp.tasks, SEP-2663). They are exported because
// backend/config validates the persisted operator surface against the very
// same figures — a bound at only one of the two layers is one an operator
// can walk around by hand-editing config.yaml. (The package's own bounds
// live next to their subject.) Every ceiling is an OVERFLOW or absurdity
// guard, not a tuning opinion, in the spirit of core/embeddedllm/limits.go.
// See specs/decisions/148-mrtr-elicitation-hitl.md and
// specs/decisions/149-mcp-tasks.md.
package mcpinput

import "time"

const (
	// DefaultMaxRoundTrips is the elicitation round-trip budget when
	// mcp.mrtr.max_round_trips is unset (zero or negative at the builder
	// layer). It mirrors fl1nt's defaultElicitationMaxRoundTrips — the value
	// the engine's own resolveElicitationMaxRoundTrips would pick for an
	// unset knob — so the two layers agree by construction; the value is
	// pinned by test on both sides.
	DefaultMaxRoundTrips = 3

	// MinMaxRoundTrips is the smallest mcp.mrtr.max_round_trips a config
	// may carry: a budget of zero means "never retry an input_required
	// call", which is the enabled=false behavior — expressing it through a
	// positive-lookin knob would be a foot-gun, so validation refuses it.
	MinMaxRoundTrips = 1

	// MaxMaxRoundTrips is the hard ceiling mcp.mrtr.max_round_trips is
	// clamped/rejected at. It mirrors fl1nt's maxElicitationRoundTripsCeiling
	// (10): a server that keeps asking for more input past this is spinning,
	// and the call must fail instead of looping. The value is pinned by test
	// on both sides of the seam.
	MaxMaxRoundTrips = 10

	// DefaultInputTimeout bounds the human wait for ONE elicitation answer
	// when mcp.mrtr.input_timeout is unset: 15 minutes — far above any
	// legitimate think-time, far below "an MCP tool wedges the agent
	// forever" (the engine seam deliberately hands the wait budget to the
	// host; this is the host's default answer).
	DefaultInputTimeout = 15 * time.Minute

	// MinInputTimeout is the smallest mcp.mrtr.input_timeout a config may
	// carry. Sub-second budgets would time a human out before the card
	// renders; one second is the floor the validation refuses below.
	MinInputTimeout = time.Second

	// MaxInputTimeout is the hard ceiling mcp.mrtr.input_timeout is rejected
	// above: 24 hours — an overflow/absurdity guard, not a tuning opinion;
	// a day-long single question is already pathological, and the value
	// keeps duration arithmetic trivially representable.
	MaxInputTimeout = 24 * time.Hour

	// DefaultTaskTimeout bounds the OVERALL lifetime of one SEP-2663 task
	// (the polling loop and every tasks/get / tasks/update / tasks/cancel
	// leg together; the elicitation wait between them excluded) when
	// mcp.tasks.timeout is unset: 30 minutes — long enough for any
	// legitimate long-running call, short enough that a wedged task server
	// cannot hold an agent turn for hours. This is the HOST's budget; the
	// fl1nt engine's own unset fallback (defaultMCPTimeout, 60s) answers a
	// raw per-server TaskTimeout of zero, which c0wrk never sends (it
	// always resolves this knob first).
	DefaultTaskTimeout = 30 * time.Minute

	// MinTaskTimeout is the smallest mcp.tasks.timeout a config may carry.
	// A sub-minute task budget is indistinguishable from a per-call
	// call_timeout — the task channel exists precisely to outlive a single
	// request leg, so one minute is the floor validation refuses below.
	MinTaskTimeout = time.Minute

	// MaxTaskTimeout is the hard ceiling mcp.tasks.timeout is rejected
	// above: 24 hours — an overflow/absurdity guard, not a tuning opinion
	// (the same figure as mcp.mrtr.input_timeout's ceiling); a day-long
	// polling loop is already pathological, and the value keeps duration
	// arithmetic trivially representable.
	MaxTaskTimeout = 24 * time.Hour
)
