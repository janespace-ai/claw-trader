package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/janespace-ai/claw-trader/service-api/internal/store"
	"github.com/janespace-ai/claw-trader/service-api/internal/testdb"
)

func TestIsSupportedInterval(t *testing.T) {
	for _, iv := range store.SupportedIntervals {
		if !store.IsSupportedInterval(iv) {
			t.Errorf("%q should be supported", iv)
		}
	}
	for _, iv := range []string{"", "13m", "2h", "1w"} {
		if store.IsSupportedInterval(iv) {
			t.Errorf("%q should NOT be supported", iv)
		}
	}
}

// TestQueryKlines seeds rows into a futures hypertable in the test schema
// via raw SQL and asserts QueryKlines returns them in ascending time order.
func TestQueryKlines(t *testing.T) {
	st := testdb.New(t)
	ctx := context.Background()

	start := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	table := fmt.Sprintf("%s.futures_1h", st.Schema())
	for i := 0; i < 3; i++ {
		ts := start.Add(time.Duration(i) * time.Hour)
		_, err := st.Pool().Exec(ctx,
			fmt.Sprintf(`INSERT INTO %s (ts, symbol, open, high, low, close, volume) VALUES ($1,$2,$3,$4,$5,$6,$7)`, table),
			ts, "BTC_USDT", 100.0+float64(i), 110.0, 95.0, 105.0+float64(i), 1234.0,
		)
		if err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}

	rows, err := st.QueryKlines(ctx, "futures", "1h", "BTC_USDT", start, start.Add(3*time.Hour))
	if err != nil {
		t.Fatalf("QueryKlines: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(rows))
	}
	if rows[0].Ts != start.Unix() {
		t.Errorf("first row ts=%d, want %d", rows[0].Ts, start.Unix())
	}
	if rows[2].C != 107.0 {
		t.Errorf("third row close=%v, want 107", rows[2].C)
	}

	// Unsupported interval returns error.
	if _, err := st.QueryKlines(ctx, "futures", "9m", "BTC_USDT", start, start.Add(time.Hour)); err == nil {
		t.Error("expected error for unsupported interval")
	}
}

func TestListActiveSymbols(t *testing.T) {
	st := testdb.New(t)
	ctx := context.Background()

	table := fmt.Sprintf("%s.symbols", st.Schema())
	pairs := []struct {
		sym  string
		rank int
	}{
		{"BTC_USDT", 1},
		{"ETH_USDT", 2},
		{"SOL_USDT", 3},
	}
	for _, p := range pairs {
		_, err := st.Pool().Exec(ctx,
			fmt.Sprintf(`INSERT INTO %s (symbol, market, rank, volume_24h_quote, status) VALUES ($1,'futures',$2,$3,'active')`, table),
			p.sym, p.rank, float64(p.rank)*1e8,
		)
		if err != nil {
			t.Fatalf("seed %s: %v", p.sym, err)
		}
	}

	got, err := st.ListActiveSymbols(ctx, "futures", 10)
	if err != nil {
		t.Fatalf("ListActiveSymbols: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3, got %d", len(got))
	}
	if got[0].Symbol != "BTC_USDT" {
		t.Errorf("order wrong: first=%s", got[0].Symbol)
	}
	// Without seeded klines, LastPrice + Change24hPct are nil — assert.
	if got[0].LastPrice != nil {
		t.Errorf("expected nil LastPrice when klines empty, got %v", *got[0].LastPrice)
	}
	if got[0].Change24hPct != nil {
		t.Errorf("expected nil Change24hPct when klines empty, got %v", *got[0].Change24hPct)
	}
}

// TestListActiveSymbols_PriceAndChange seeds both symbols and 5m klines
// (one recent + one ~24h ago) and asserts that LastPrice +
// Change24hPct are populated correctly.
func TestListActiveSymbols_PriceAndChange(t *testing.T) {
	st := testdb.New(t)
	ctx := context.Background()

	symbols := fmt.Sprintf("%s.symbols", st.Schema())
	klines := fmt.Sprintf("%s.futures_5m", st.Schema())

	if _, err := st.Pool().Exec(ctx,
		fmt.Sprintf(`INSERT INTO %s (symbol, market, rank, volume_24h_quote, status) VALUES ($1,'futures',$2,$3,'active')`, symbols),
		"BTC_USDT", 1, 1e9,
	); err != nil {
		t.Fatalf("seed symbol: %v", err)
	}

	now := time.Now().UTC()
	// 24h-ago bar: close=100
	if _, err := st.Pool().Exec(ctx,
		fmt.Sprintf(`INSERT INTO %s (ts, symbol, open, high, low, close, volume) VALUES ($1,$2,$3,$4,$5,$6,$7)`, klines),
		now.Add(-25*time.Hour), "BTC_USDT", 99.0, 101.0, 98.0, 100.0, 1234.0,
	); err != nil {
		t.Fatalf("seed prev kline: %v", err)
	}
	// Recent bar: close=110 → +10%
	if _, err := st.Pool().Exec(ctx,
		fmt.Sprintf(`INSERT INTO %s (ts, symbol, open, high, low, close, volume) VALUES ($1,$2,$3,$4,$5,$6,$7)`, klines),
		now.Add(-5*time.Minute), "BTC_USDT", 109.0, 111.0, 108.0, 110.0, 5678.0,
	); err != nil {
		t.Fatalf("seed recent kline: %v", err)
	}

	got, err := st.ListActiveSymbols(ctx, "futures", 10)
	if err != nil {
		t.Fatalf("ListActiveSymbols: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 symbol, got %d", len(got))
	}
	row := got[0]
	if row.LastPrice == nil || *row.LastPrice != 110.0 {
		t.Errorf("LastPrice = %v, want 110", row.LastPrice)
	}
	if row.Change24hPct == nil {
		t.Fatalf("Change24hPct unexpectedly nil")
	}
	if pct := *row.Change24hPct; pct < 9.99 || pct > 10.01 {
		t.Errorf("Change24hPct = %v, want ~10", pct)
	}
}

// TestListActiveSymbols_StaleData verifies the change_24h_pct
// computation works even when ALL bars in the DB are days old
// (data-aggregator hasn't been ingesting fresh data).  Previously
// the 25h window + cutoff-from-NOW combo silently produced 0% for
// every symbol because the same single bar qualified as both
// "latest" and "prev" — bug fixed by widening the window to 7d
// and pinning the cutoff to last.ts - 24h instead of NOW - 24h.
func TestListActiveSymbols_StaleData(t *testing.T) {
	st := testdb.New(t)
	ctx := context.Background()

	symbols := fmt.Sprintf("%s.symbols", st.Schema())
	klines := fmt.Sprintf("%s.futures_5m", st.Schema())

	if _, err := st.Pool().Exec(ctx,
		fmt.Sprintf(`INSERT INTO %s (symbol, market, rank, volume_24h_quote, status) VALUES ($1,'futures',$2,$3,'active')`, symbols),
		"BTC_USDT", 1, 1e9,
	); err != nil {
		t.Fatalf("seed symbol: %v", err)
	}

	// All bars are 3-4 days old.  No bars in last 25h.
	now := time.Now().UTC()
	staleBarTs := now.Add(-3 * 24 * time.Hour)
	// "24h-before-latest" bar: 4 days ago, close=200
	if _, err := st.Pool().Exec(ctx,
		fmt.Sprintf(`INSERT INTO %s (ts, symbol, open, high, low, close, volume) VALUES ($1,$2,$3,$4,$5,$6,$7)`, klines),
		staleBarTs.Add(-25*time.Hour), "BTC_USDT", 199.0, 201.0, 198.0, 200.0, 1234.0,
	); err != nil {
		t.Fatalf("seed stale prev: %v", err)
	}
	// Latest stale bar: 3 days ago, close=220 → +10%
	if _, err := st.Pool().Exec(ctx,
		fmt.Sprintf(`INSERT INTO %s (ts, symbol, open, high, low, close, volume) VALUES ($1,$2,$3,$4,$5,$6,$7)`, klines),
		staleBarTs, "BTC_USDT", 219.0, 221.0, 218.0, 220.0, 5678.0,
	); err != nil {
		t.Fatalf("seed stale latest: %v", err)
	}

	got, err := st.ListActiveSymbols(ctx, "futures", 10)
	if err != nil {
		t.Fatalf("ListActiveSymbols: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 symbol, got %d", len(got))
	}
	row := got[0]
	if row.LastPrice == nil || *row.LastPrice != 220.0 {
		t.Errorf("LastPrice = %v, want 220 (stale latest)", row.LastPrice)
	}
	if row.Change24hPct == nil {
		t.Fatal("Change24hPct unexpectedly nil — stale-data bug not fixed")
	}
	if pct := *row.Change24hPct; pct < 9.99 || pct > 10.01 {
		t.Errorf("Change24hPct = %v, want ~10 even with stale data", pct)
	}
}

// TestListActiveSymbols_SingleStaleBar verifies the specific
// regression: when a symbol has exactly ONE bar in the lookback
// window, change_24h_pct should be nil (we genuinely lack a 24h-ago
// comparison point), NOT 0% from accidentally comparing the bar to
// itself.
func TestListActiveSymbols_SingleStaleBar(t *testing.T) {
	st := testdb.New(t)
	ctx := context.Background()

	symbols := fmt.Sprintf("%s.symbols", st.Schema())
	klines := fmt.Sprintf("%s.futures_5m", st.Schema())

	if _, err := st.Pool().Exec(ctx,
		fmt.Sprintf(`INSERT INTO %s (symbol, market, rank, volume_24h_quote, status) VALUES ($1,'futures',$2,$3,'active')`, symbols),
		"BTC_USDT", 1, 1e9,
	); err != nil {
		t.Fatalf("seed symbol: %v", err)
	}
	// Exactly one bar in the recent window — no prev to compare to.
	if _, err := st.Pool().Exec(ctx,
		fmt.Sprintf(`INSERT INTO %s (ts, symbol, open, high, low, close, volume) VALUES ($1,$2,$3,$4,$5,$6,$7)`, klines),
		time.Now().UTC().Add(-10*time.Minute), "BTC_USDT", 99.0, 101.0, 98.0, 100.0, 1234.0,
	); err != nil {
		t.Fatalf("seed: %v", err)
	}

	got, err := st.ListActiveSymbols(ctx, "futures", 10)
	if err != nil {
		t.Fatalf("ListActiveSymbols: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1, got %d", len(got))
	}
	if got[0].LastPrice == nil || *got[0].LastPrice != 100.0 {
		t.Errorf("LastPrice = %v, want 100", got[0].LastPrice)
	}
	// CRITICAL: must be nil, not 0%.  Frontend renders "—" for nil
	// and "0.00%" for 0 — those have very different meanings.
	if got[0].Change24hPct != nil {
		t.Errorf("Change24hPct = %v, want nil (single bar — no comparison)", *got[0].Change24hPct)
	}
}

func TestQueryGaps(t *testing.T) {
	st := testdb.New(t)
	ctx := context.Background()

	table := fmt.Sprintf("%s.gaps", st.Schema())
	_, err := st.Pool().Exec(ctx,
		fmt.Sprintf(`INSERT INTO %s (symbol, market, interval, gap_from, gap_to, missing_bars, status) VALUES ($1,'futures','5m', now() - interval '2 hours', now() - interval '1 hour', 12, 'detected')`, table),
		"BTC_USDT",
	)
	if err != nil {
		t.Fatalf("seed gap: %v", err)
	}

	got, err := st.QueryGaps(ctx, store.GapFilter{Symbol: "BTC_USDT"})
	if err != nil {
		t.Fatalf("QueryGaps: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1, got %d", len(got))
	}
	if got[0].MissingBars != 12 {
		t.Errorf("missing_bars=%d, want 12", got[0].MissingBars)
	}

	none, err := st.QueryGaps(ctx, store.GapFilter{Symbol: "ETH_USDT"})
	if err != nil {
		t.Fatalf("QueryGaps (none): %v", err)
	}
	if len(none) != 0 {
		t.Errorf("expected 0 for ETH_USDT, got %d", len(none))
	}
}
