package ws

import (
	"context"
	"fmt"
	"time"
)

// healthLoop ticks every cfg.HealthCheckPeriodSec and signals
// reconnect on either silence or sparseness.  See spec
// requirements "Reconnect on Connection Silence" + "Reconnect on
// Subscription Sparseness".
func (i *Ingester) healthLoop(ctx context.Context, signal chan<- string) {
	period := time.Duration(i.cfg.HealthCheckPeriodSec) * time.Second
	silenceWindow := time.Duration(i.cfg.SilenceReconnectSec) * time.Second
	sparseWindow := time.Duration(i.cfg.SparsenessSymbolWindowSec) * time.Second
	pct := i.cfg.SparsenessReconnectPct

	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if reason := i.evaluate(silenceWindow, sparseWindow, pct); reason != "" {
			select {
			case signal <- reason:
			default:
			}
			return
		}
	}
}

// evaluate returns a non-empty reason string when reconnect should
// fire; empty when healthy.  Pure function over the snapshot —
// trivially testable.
func (i *Ingester) evaluate(silenceWindow, sparseWindow time.Duration, pct float64) string {
	now := time.Now().Unix()
	last := i.state.LastAnyMsgTs()
	subs := i.state.SubsCount()

	// Silence — only triggers AFTER we've received at least one
	// message (so a slow first connect doesn't immediately self-trip).
	if last > 0 {
		age := now - last
		if age > int64(silenceWindow.Seconds()) {
			return fmt.Sprintf("silent for %ds (threshold %ds)", age, int64(silenceWindow.Seconds()))
		}
	}
	// Sparseness — needs at least one symbol subscribed.
	if subs > 0 && pct > 0 {
		cutoff := now - int64(sparseWindow.Seconds())
		silent := i.state.SilentSymbolsCount(cutoff)
		ratio := float64(silent) / float64(subs)
		if ratio >= pct {
			return fmt.Sprintf("%d/%d silent symbols (>= %.0f%%)", silent, subs, pct*100)
		}
	}
	return ""
}
