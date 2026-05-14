// Package ingest is the parent of the three long-running loops added by
// the ws-realtime-and-gap-monitor change:
//
//   - ws/      — WebSocket subscription to Gate.io futures.candlesticks.
//                Persists each closed 5m bar via UPSERT.
//   - gapmon/  — Periodic gap scan + REST repair (without overwriting
//                bars already populated by WS).
//   - rollup/  — Periodic 5m → higher-interval roll-up cron.
//
// Each implements the Loop interface so cmd/server/main.go can orchestrate
// them uniformly: launch each in a goroutine with panic-recover, cancel
// via shared context on SIGTERM.
package ingest

import "context"

// Loop is the contract every ingest goroutine satisfies.
//
// Start blocks until ctx is cancelled.  Implementations are responsible
// for their own internal scheduling (tickers, reconnect backoff, etc.) —
// the orchestrator just gives them ctx and lets them run.  A non-nil
// return value means the loop exited unexpectedly; the orchestrator
// logs it but does NOT restart the loop in v1 (operator restarts the
// process).
type Loop interface {
	// Start runs the loop.  Returns when ctx is cancelled, or with an
	// error if the loop hits an unrecoverable failure.
	Start(ctx context.Context) error

	// Name is a short identifier used for log prefixes (e.g. "ws",
	// "gapmon", "rollup").
	Name() string
}
