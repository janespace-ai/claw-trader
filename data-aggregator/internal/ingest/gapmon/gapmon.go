// Package gapmon implements the periodic recent-window gap scan
// + REST repair for the data-aggregator.  See spec capability
// `data-freshness-monitor`.
package gapmon

import (
	"context"
	"log"
	"time"

	"github.com/janespace-ai/claw-trader/data-aggregator/internal/config"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/fetcher"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/store"
)

// Monitor scans recent-window gaps every N minutes and fills via REST.
type Monitor struct {
	cfg      config.GapMonitorConfig
	market   string
	interval string // e.g. "5m"
	store    *store.Store
	fetcher  *fetcher.APIFetcher
	symbols  []string
}

// NewMonitor wires deps.
func NewMonitor(cfg config.GapMonitorConfig, market, interval string,
	st *store.Store, f *fetcher.APIFetcher, symbols []string) *Monitor {
	return &Monitor{
		cfg: cfg, market: market, interval: interval,
		store: st, fetcher: f, symbols: symbols,
	}
}

func (m *Monitor) Name() string { return "gapmon" }

// Start runs the scan loop until ctx cancels.
func (m *Monitor) Start(ctx context.Context) error {
	if len(m.symbols) == 0 {
		log.Printf("[gapmon] no symbols; idle")
		<-ctx.Done()
		return nil
	}
	t := time.NewTicker(time.Duration(m.cfg.TickPeriodSec) * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		m.scanOnce(ctx)
	}
}

// scanOnce runs one tick across every symbol.  Per-symbol throttle
// prevents a recovery-from-outage tick from firing 1500 simultaneous
// REST requests.
func (m *Monitor) scanOnce(ctx context.Context) {
	intervalSec := intervalToSeconds(m.interval)
	if intervalSec == 0 {
		log.Printf("[gapmon] unknown interval %q; aborting tick", m.interval)
		return
	}
	to := time.Now().UTC().Truncate(time.Duration(intervalSec) * time.Second)
	from := to.Add(-time.Duration(m.cfg.ScanWindowSec) * time.Second)
	throttle := time.Duration(m.cfg.PerSymbolThrottleMs) * time.Millisecond

	totalGaps := 0
	totalFilled := 0
	for _, sym := range m.symbols {
		select {
		case <-ctx.Done():
			return
		default:
		}
		filled, gaps := m.scanSymbol(ctx, sym, from, to, intervalSec)
		totalGaps += gaps
		totalFilled += filled
		if throttle > 0 && len(m.symbols) > 1 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(throttle):
			}
		}
	}
	if totalGaps == 0 {
		log.Printf("[gapmon] scanned %d symbols, 0 gaps", len(m.symbols))
	} else {
		log.Printf("[gapmon] scanned %d symbols, %d gaps, %d filled",
			len(m.symbols), totalGaps, totalFilled)
	}
}

// scanSymbol returns (filled, gapsDetected) counts.
func (m *Monitor) scanSymbol(ctx context.Context, symbol string, from, to time.Time, intervalSec int) (int, int) {
	missing, err := m.store.MissingTimestamps(ctx, m.market, m.interval, symbol, from, to, intervalSec)
	if err != nil {
		log.Printf("[gapmon] missing-ts %s: %v", symbol, err)
		return 0, 0
	}
	if len(missing) == 0 {
		return 0, 0
	}
	// Fetch a small page that overlaps the gap range.  We start at
	// the earliest missing ts; Gate returns ≥ that ts in ASC order
	// and we INSERT-IF-ABSENT each row, which naturally fills every
	// missing slot in one (or two) REST calls.
	bars, err := m.fetcher.FetchRange(ctx, symbol, m.interval, missing[0],
		max(len(missing)+5, 50))
	if err != nil {
		log.Printf("[gapmon] fetch %s @ %s: %v", symbol, missing[0].Format(time.RFC3339), err)
		return 0, len(missing)
	}
	missingSet := make(map[int64]struct{}, len(missing))
	for _, t := range missing {
		missingSet[t.Unix()] = struct{}{}
	}
	filled := 0
	for _, c := range bars {
		if _, ok := missingSet[c.Ts.Unix()]; !ok {
			continue
		}
		if err := m.store.InsertCandleIfAbsent(ctx, m.market, m.interval, c); err != nil {
			log.Printf("[gapmon] insert %s @ %s: %v", c.Symbol, c.Ts.Format(time.RFC3339), err)
			continue
		}
		filled++
	}
	return filled, len(missing)
}

// intervalToSeconds is a tiny helper covering the supported intervals.
// Returns 0 for unknown.
func intervalToSeconds(iv string) int {
	switch iv {
	case "5m":
		return 5 * 60
	case "15m":
		return 15 * 60
	case "30m":
		return 30 * 60
	case "1h":
		return 60 * 60
	case "4h":
		return 4 * 60 * 60
	case "1d":
		return 24 * 60 * 60
	default:
		return 0
	}
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
