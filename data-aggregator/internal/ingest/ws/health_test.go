package ws

import (
	"testing"
	"time"

	"github.com/janespace-ai/claw-trader/data-aggregator/internal/config"
)

func newTestIngester(subs int) *Ingester {
	cfg := config.RealtimeConfig{
		HealthCheckPeriodSec:      10,
		SilenceReconnectSec:       300,
		SparsenessReconnectPct:    0.8,
		SparsenessSymbolWindowSec: 300,
	}
	syms := make([]string, subs)
	for i := range syms {
		syms[i] = "SYM" + string(rune('A'+i))
	}
	i := NewIngester(cfg, "futures", nil, syms)
	i.state.SetSubsCount(subs)
	return i
}

func TestEvaluate_HealthyEmpty(t *testing.T) {
	i := newTestIngester(5)
	// No messages received yet → silence trigger DOESN'T fire (waits
	// for first message).  Sparseness trigger DOES fire because every
	// sub is silent, but only if we mark at least one message? No:
	// with 0 lastAnyMsgTs, silence is skipped per evaluate's guard.
	// And sparseness counts never-seen as silent.
	got := i.evaluate(5*time.Minute, 5*time.Minute, 0.8)
	// All 5 are silent → 5/5 = 100% >= 80% → reconnect.
	if got == "" {
		t.Errorf("expected sparseness trigger, got empty (no reconnect)")
	}
}

func TestEvaluate_AllFresh(t *testing.T) {
	i := newTestIngester(5)
	now := time.Now().Unix()
	for j := 0; j < 5; j++ {
		i.state.MarkMessage("SYM"+string(rune('A'+j)), now)
	}
	got := i.evaluate(5*time.Minute, 5*time.Minute, 0.8)
	if got != "" {
		t.Errorf("all fresh → no reconnect; got %q", got)
	}
}

func TestEvaluate_SilenceTrigger(t *testing.T) {
	i := newTestIngester(5)
	now := time.Now().Unix()
	// Pretend last msg was 6 minutes ago.
	i.state.lastAnyMsgTs.Store(now - 360)
	for j := 0; j < 5; j++ {
		i.state.MarkMessage("SYM"+string(rune('A'+j)), now-360)
	}
	got := i.evaluate(5*time.Minute, 5*time.Minute, 0.8)
	if got == "" {
		t.Error("expected silence trigger after 6min")
	}
}

func TestEvaluate_SparsenessTrigger(t *testing.T) {
	i := newTestIngester(10)
	now := time.Now().Unix()
	// 8 of 10 silent (last msg 10min ago); 2 fresh.
	for j := 0; j < 8; j++ {
		i.state.MarkMessage("SYM"+string(rune('A'+j)), now-600)
	}
	for j := 8; j < 10; j++ {
		i.state.MarkMessage("SYM"+string(rune('A'+j)), now)
	}
	i.state.lastAnyMsgTs.Store(now) // overall not silent
	got := i.evaluate(5*time.Minute, 5*time.Minute, 0.8)
	if got == "" {
		t.Error("expected sparseness trigger at 8/10 silent")
	}
}
