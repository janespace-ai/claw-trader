package store

import (
	"context"
	"fmt"
	"time"
)

// SupportedIntervals enumerates the interval strings matching data-aggregator's
// hypertables `claw.futures_{interval}`. Kept as a package-level slice so the
// handler can validate input and return the allowed values in error payloads.
var SupportedIntervals = []string{"5m", "15m", "30m", "1h", "4h", "1d"}

// IsSupportedInterval reports whether the given interval matches one of the
// futures hypertables that data-aggregator populates.
func IsSupportedInterval(interval string) bool {
	for _, s := range SupportedIntervals {
		if s == interval {
			return true
		}
	}
	return false
}

// Kline mirrors the JSON shape previously returned by data-aggregator's
// /api/klines endpoint. Fields are intentionally single-letter to preserve
// wire compatibility with the desktop-client.
type Kline struct {
	Ts          int64    `json:"ts"`
	O           float64  `json:"o"`
	H           float64  `json:"h"`
	L           float64  `json:"l"`
	C           float64  `json:"c"`
	V           float64  `json:"v"`
	QuoteVolume *float64 `json:"qv,omitempty"`
}

// QueryKlines reads OHLCV rows from the shared Timescale hypertable populated
// by data-aggregator. The caller MUST validate interval via IsSupportedInterval
// before calling; we format it into the table name with no further escaping.
// `from` and `to` are inclusive on both ends. Rows are returned in ascending
// time order.
func (s *Store) QueryKlines(ctx context.Context, market, interval, symbol string, from, to time.Time) ([]Kline, error) {
	if !IsSupportedInterval(interval) {
		return nil, fmt.Errorf("unsupported interval %q", interval)
	}
	if market == "" {
		market = "futures"
	}
	// Table name is {schema}.{market}_{interval} — data-aggregator writes
	// the rows; service-api reads from the same schema.
	table := fmt.Sprintf("%s.%s_%s", s.schema, market, interval)

	query := fmt.Sprintf(`
		SELECT ts, open, high, low, close, volume, quote_volume
		FROM %s
		WHERE symbol = $1 AND ts >= $2 AND ts <= $3
		ORDER BY ts ASC
	`, table)

	rows, err := s.pool.Query(ctx, query, symbol, from, to)
	if err != nil {
		return nil, fmt.Errorf("query klines: %w", err)
	}
	defer rows.Close()

	result := make([]Kline, 0, 1024)
	for rows.Next() {
		var (
			ts                              time.Time
			o, h, l, c, v                   float64
			qv                              *float64
		)
		if err := rows.Scan(&ts, &o, &h, &l, &c, &v, &qv); err != nil {
			return nil, err
		}
		result = append(result, Kline{
			Ts: ts.Unix(), O: o, H: h, L: l, C: c, V: v, QuoteVolume: qv,
		})
	}
	return result, rows.Err()
}

// Symbol mirrors data-aggregator's symbol payload shape.
//
// LastPrice + Change24hPct (added in workspace-market-depth-and-indicators)
// are populated by ListActiveSymbols via a LATERAL JOIN against the
// 5m klines hypertable.  Both fields are nullable: cold-cache symbols
// or symbols with no recent bars surface as null on the wire.
type Symbol struct {
	Symbol         string    `json:"symbol"`
	Market         string    `json:"market"`
	Rank           *int      `json:"rank"`
	Volume24hQuote float64   `json:"volume_24h_quote"`
	LastPrice      *float64  `json:"last_price"`
	Change24hPct   *float64  `json:"change_24h_pct"`
	Status         string    `json:"status"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// ListActiveSymbols returns ranked active symbols for a given market.
//
// Each row is enriched with LastPrice (close of the most recent 5m bar)
// and Change24hPct (percent change vs the close ~24h ago).  Both are
// nullable: when the underlying join returns no matching klines row,
// the field is left as nil and the JSON wire format emits null.
//
// Implementation: two queries instead of a single LATERAL JOIN.  The
// LATERAL pattern was elegant but devastating against the Timescale
// hypertable in production — 250 symbols × 2 LATERALs forced 500
// chunk-by-chunk scans without an `(symbol, ts DESC)` covering index,
// taking >60 s.  The new shape uses one chunk-bounded scan
// (`ts >= now - 25h`) to pull a small bar set into memory, then
// computes last + prev close per symbol in Go.  Bar set size for 250
// symbols × 25h × 12 bars/h ≈ 75 k rows, fits comfortably and the
// chunk-scan is what Timescale is built for.
func (s *Store) ListActiveSymbols(ctx context.Context, market string, limit int) ([]Symbol, error) {
	if market == "" {
		market = "futures"
	}
	if limit <= 0 {
		limit = 300
	}

	// 1) Active symbol metadata (fast — small `claw.symbols` table).
	symRows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT symbol, market, rank, COALESCE(volume_24h_quote, 0), status, updated_at
		FROM %s.symbols
		WHERE market = $1 AND rank IS NOT NULL AND status = 'active'
		ORDER BY rank ASC
		LIMIT $2
	`, s.schema), market, limit)
	if err != nil {
		return nil, fmt.Errorf("list symbols: %w", err)
	}
	defer symRows.Close()

	result := make([]Symbol, 0, limit)
	universe := make([]string, 0, limit)
	for symRows.Next() {
		var sym Symbol
		var rank *int
		if err := symRows.Scan(&sym.Symbol, &sym.Market, &rank, &sym.Volume24hQuote, &sym.Status, &sym.UpdatedAt); err != nil {
			return nil, err
		}
		sym.Rank = rank
		result = append(result, sym)
		universe = append(universe, sym.Symbol)
	}
	if err := symRows.Err(); err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return result, nil
	}

	// 2) Pull the last ~25 hours of 5m bars for every symbol in one
	//    chunk-scoped scan — Timescale's chunk-by-time partitioning
	//    handles this efficiently regardless of per-symbol indexing.
	//    Then compute last + prev close per symbol in Go.
	klinesTable := fmt.Sprintf("%s.%s_5m", s.schema, market)
	barRows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT symbol, ts, close
		FROM %s
		WHERE symbol = ANY($1) AND ts >= NOW() - INTERVAL '25 hours'
		ORDER BY symbol, ts
	`, klinesTable), universe)
	if err != nil {
		// Soft-fail: still return the symbols, just with nil price/pct.
		// (e.g. cold start before any klines exist for the market.)
		return result, nil
	}
	defer barRows.Close()

	// Walk the bars (already sorted by symbol asc, then ts asc) and for
	// each symbol track the latest close + the latest close at-or-before
	// the 24h cutoff.
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	type priceTrack struct {
		last *float64
		prev *float64
	}
	tracks := make(map[string]*priceTrack, len(universe))
	for barRows.Next() {
		var (
			symbol string
			ts     time.Time
			close  float64
		)
		if err := barRows.Scan(&symbol, &ts, &close); err != nil {
			return nil, err
		}
		t, ok := tracks[symbol]
		if !ok {
			t = &priceTrack{}
			tracks[symbol] = t
		}
		c := close // copy so &close doesn't alias the loop variable
		t.last = &c
		if !ts.After(cutoff) {
			t.prev = &c
		}
	}
	if err := barRows.Err(); err != nil {
		return nil, err
	}

	for i := range result {
		t, ok := tracks[result[i].Symbol]
		if !ok {
			continue
		}
		result[i].LastPrice = t.last
		if t.last != nil && t.prev != nil && *t.prev != 0 {
			pct := (*t.last - *t.prev) / *t.prev * 100
			result[i].Change24hPct = &pct
		}
	}
	return result, nil
}

// Gap mirrors data-aggregator's gap payload shape.
type Gap struct {
	ID          int64     `json:"id"`
	Symbol      string    `json:"symbol"`
	Market      string    `json:"market"`
	Interval    string    `json:"interval"`
	GapFrom     time.Time `json:"gap_from"`
	GapTo       time.Time `json:"gap_to"`
	MissingBars int       `json:"missing_bars"`
	Status      string    `json:"status"`
	RetryCount  int       `json:"retry_count"`
	LastError   string    `json:"error,omitempty"`
	DetectedAt  time.Time `json:"detected_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// GapFilter narrows QueryGaps results. Empty strings mean "any".
type GapFilter struct {
	Symbol   string
	Market   string
	Interval string
	Status   string
	Limit    int
}

// QueryGaps reads gap records from the shared `claw.gaps` table.
func (s *Store) QueryGaps(ctx context.Context, f GapFilter) ([]Gap, error) {
	conditions := "1=1"
	args := []any{}
	add := func(col, val string) {
		if val == "" {
			return
		}
		args = append(args, val)
		conditions = fmt.Sprintf("%s AND %s = $%d", conditions, col, len(args))
	}
	add("symbol", f.Symbol)
	if f.Market == "" {
		f.Market = "futures"
	}
	add("market", f.Market)
	add("interval", f.Interval)
	add("status", f.Status)

	limit := f.Limit
	if limit <= 0 {
		limit = 500
	}
	args = append(args, limit)
	limitArg := fmt.Sprintf("$%d", len(args))

	sql := fmt.Sprintf(`
		SELECT id, symbol, market, interval, gap_from, gap_to, missing_bars,
		       status, retry_count, COALESCE(error, ''), detected_at, COALESCE(repaired_at, detected_at)
		FROM %s.gaps
		WHERE %s
		ORDER BY detected_at DESC
		LIMIT %s
	`, s.schema, conditions, limitArg)

	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("query gaps: %w", err)
	}
	defer rows.Close()

	result := []Gap{}
	for rows.Next() {
		var g Gap
		if err := rows.Scan(&g.ID, &g.Symbol, &g.Market, &g.Interval,
			&g.GapFrom, &g.GapTo, &g.MissingBars, &g.Status,
			&g.RetryCount, &g.LastError, &g.DetectedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		result = append(result, g)
	}
	return result, rows.Err()
}
