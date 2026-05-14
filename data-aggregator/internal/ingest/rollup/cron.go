// Package rollup is the periodic 5m → derived-interval roll-up cron.
// See spec capability `aggregator-bootstrap` (modified) — the
// existing aggregator was boot-only; this cron keeps it firing
// every few minutes so derived hypertables (15m/30m/1h/4h/1d)
// stay current as new 5m WS bars land.
package rollup

import (
	"context"
	"log"
	"time"

	"github.com/janespace-ai/claw-trader/data-aggregator/internal/aggregator"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/config"
)

// Cron runs the rollup loop.
type Cron struct {
	cfg  config.RollupConfig
	agg  *aggregator.Aggregator
}

// NewCron wires the deps.
func NewCron(cfg config.RollupConfig, agg *aggregator.Aggregator) *Cron {
	return &Cron{cfg: cfg, agg: agg}
}

func (c *Cron) Name() string { return "rollup" }

// Start ticks every cfg.TickPeriodSec and re-aggregates every derived
// interval over the last cfg.ScanWindowSec.  Aggregator's
// `ON CONFLICT DO NOTHING` makes re-runs idempotent.
func (c *Cron) Start(ctx context.Context) error {
	t := time.NewTicker(time.Duration(c.cfg.TickPeriodSec) * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		c.tick(ctx)
	}
}

func (c *Cron) tick(ctx context.Context) {
	to := time.Now().UTC()
	from := to.Add(-time.Duration(c.cfg.ScanWindowSec) * time.Second)
	var failed []string
	for _, target := range aggregator.DerivedIntervals {
		if err := c.agg.Aggregate(ctx, target, from, to); err != nil {
			log.Printf("[rollup] %s: %v", target, err)
			failed = append(failed, target)
		}
	}
	if len(failed) == 0 {
		log.Printf("[rollup] aggregated %d intervals", len(aggregator.DerivedIntervals))
	} else {
		log.Printf("[rollup] aggregated %d intervals, %d failed: %v",
			len(aggregator.DerivedIntervals)-len(failed), len(failed), failed)
	}
}
