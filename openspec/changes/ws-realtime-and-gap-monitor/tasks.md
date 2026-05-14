# Tasks — WS Realtime + Gap Monitor

## 1. Foundation

- [x] 1.1 `cd data-aggregator && go get github.com/coder/websocket@v1.x`
  (vendored as a top-level dep; pin a specific minor in go.mod).
- [x] 1.2 New package `internal/ingest/` (parent for both `ws` and
  `gapmon`).
- [x] 1.3 Define a small interface in `internal/ingest/types.go`:
  ```go
  type Loop interface {
      Start(ctx context.Context) error  // blocking; returns when ctx cancelled
      Name() string                      // for logs
  }
  ```
  WSIngester / GapMonitor / RollupCron each implement it.

## 2. WS ingester (`internal/ingest/ws/`)

- [x] 2.1 `ws.go`: `type Ingester struct{ store, gateioCfg, subs []string,
  state *atomicState }`.  Constructor `NewIngester(...)`.
- [x] 2.2 `connect.go`: `dial()` opens the WS, reads server hello,
  sends N `subscribe` frames covering all symbols at 5m.  Returns
  `*websocket.Conn` or error.
- [x] 2.3 `messages.go`: parse Gate.io candlesticks frames into a
  typed `BarUpdate{Symbol, Ts, OHLC, Volume, IsFinished}`.
- [x] 2.4 `persist.go`: `upsertClosedBar(ctx, store, BarUpdate)` —
  `INSERT ... ON CONFLICT (symbol, ts) DO UPDATE`.
- [x] 2.5 `health.go`: 10-second ticker that reads the in-memory
  `lastMsgTs` map, computes silence + sparseness, returns a
  `HealthDecision { reconnect bool, reason string }`.
- [x] 2.6 `backoff.go`: pure func
  `nextBackoff(attempt int) time.Duration` implementing 1→2→4→8→
  16→32→60s cap.  Reset hook after first-message-received.
- [x] 2.7 `Start()`: outer loop dial → loop until error/health
  trigger → close → backoff → repeat.
- [x] 2.8 Unit tests: `health_test.go` (silence + sparseness
  triggers), `backoff_test.go`, `messages_test.go` (Gate.io frame
  parsing against a fixture).

## 3. Gap monitor (`internal/ingest/gapmon/`)

- [x] 3.1 `gapmon.go`: `type Monitor struct{ store, fetcher,
  symbols []string }`.  Constructor takes the api_fetcher and the
  symbol list.
- [x] 3.2 `Start()`: 2-minute ticker; for each tick, for each
  symbol, query missing slots in last 30 min.
- [x] 3.3 `repair.go`: per missing slot, call
  `apiFetcher.FetchOne(symbol, ts)` then INSERT ON CONFLICT DO
  NOTHING.  Sleep 5 s between symbols.
- [x] 3.4 `gap.go`: helper
  `findGaps(store, symbol, fromTs, toTs) []time.Time` reusing
  existing `internal/gap/detector` logic where possible.
- [x] 3.5 Unit tests: `gapmon_test.go` covering "no gaps → no
  fetches", "1 gap → 1 fetch", "REST race with WS write → no
  overwrite".

## 4. Roll-up cron

- [x] 4.1 `internal/ingest/rollup/cron.go`: 5-minute ticker; calls
  `aggregator.AggregateRange(symbol, now-1h, now)` for each
  active symbol.  Reuses existing `internal/aggregator` package.
- [x] 4.2 Unit test: `cron_test.go` confirms the ticker fires +
  the aggregate call is idempotent on a re-run.

## 5. /healthz enrichment

- [x] 5.1 Modify `internal/router/router.go` (or wherever
  `/healthz` lives) to accept a `func() WSStatus` callback.
- [x] 5.2 `WSStatus` shape:
  ```go
  type WSStatus struct {
      Connected           bool  `json:"connected"`
      LastMsgAgeSec       int64 `json:"last_msg_age_sec"`
      SilentSymbolsCount  int   `json:"silent_symbols_count"`
      ReconnectsTotal     int64 `json:"reconnects_total"`
  }
  ```
- [x] 5.3 `cmd/server/main.go` wires the WS ingester's atomicState
  → callback so /healthz reflects live state.
- [x] 5.4 Update the `/healthz` JSON response to embed under
  `ws: {...}`.

## 6. Boot orchestration (`cmd/server/main.go`)

- [x] 6.1 After `store.New + Migrate`, instantiate WSIngester,
  GapMonitor, RollupCron.
- [x] 6.2 Launch all four loops in goroutines (existing RunBoot +
  the three new).  Each goroutine's panic SHALL be recovered +
  logged so one crashing loop doesn't take down the others.
- [x] 6.3 Update the existing `[ws]` future-work comment to
  reflect the new lifecycle.
- [x] 6.4 Ensure SIGTERM handler cancels the parent context so
  every goroutine exits cleanly.

## 7. Config

- [x] 7.1 Add to `internal/config/config.go`:
  ```yaml
  realtime:
    ws_url: "wss://fx-ws.gateio.ws/v4/ws/usdt"
    ws_subscribe_interval: "5m"
    health_check_period: "10s"
    silence_reconnect_threshold: "5m"
    sparseness_reconnect_pct: 0.8
    backoff_initial: "1s"
    backoff_cap: "60s"
  gap_monitor:
    tick_period: "2m"
    scan_window: "30m"
    per_symbol_throttle: "5s"
  rollup:
    tick_period: "5m"
    scan_window: "1h"
  ```
  All fields have defaults; YAML override is optional.
- [x] 7.2 `data-aggregator/config.yaml` + `config.test.yaml` get
  the new sections (defaults).

## 8. Integration smoke

- [x] 8.1 `make test-aggregator` (or equivalent) passes — Go
  build + vet + unit tests across all new packages.
- [x] 8.2 Manual smoke on local Docker: bring up postgres +
  data-aggregator, watch logs for `[ws] connected`, `[gapmon]
  scanned`, `[rollup] aggregated` over ~10 minutes; verify rows
  flowing into `claw.futures_5m` for the latest bar.
- [x] 8.3 Curl `/healthz` and confirm `ws.connected = true`.

## 9. Docs

- [x] 9.1 New release notes
  `docs/release-notes/ws-realtime-and-gap-monitor.md`.
- [x] 9.2 Update `data-aggregator/README.md` (if it exists) with
  the new continuous-mode behavior + `/healthz` ws fields.
