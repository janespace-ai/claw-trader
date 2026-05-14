# WS Realtime + Gap Monitor for data-aggregator

## Why

Today's `data-aggregator` is **batch-only**: it boots, runs a one-shot
S3 backfill + REST gap-fill, then sits idle until SIGTERM.  The only
way fresh K-lines reach the database is by restarting the service or
by an out-of-band cron — neither happens in the deployed setup.
Symptom: chart's rightmost bar is always minutes-to-hours stale,
and after the boot pipeline finishes there is no automated mechanism
to keep the `claw.futures_*` tables current.

This change adds two long-running loops to the aggregator so it
becomes a **continuously-fresh data source**:

1. **WS ingester** subscribes to Gate.io's `futures.candlesticks 5m`
   channel for every active symbol and writes each bar's final
   close to the DB on bar-close.
2. **Gap monitor** scans the recent window every couple of minutes
   and fills any holes via the existing REST `api_fetcher`.

Together they cover the two failure modes:
- WS connection healthy → realtime data flows in.
- WS dropped / silent → gap monitor catches up via REST within
  ~2 minutes.

## What Changes

### 1. New WS ingester (`internal/ingest/ws/`)

- New goroutine started from `cmd/server/main.go` AFTER store init,
  IN PARALLEL with `RunBoot` (the existing S3 + REST backfill).
- Connects to `wss://fx-ws.gateio.ws/v4/ws/usdt`.
- Subscribes to `futures.candlesticks 5m` for every symbol matching
  `rank IS NOT NULL AND status = 'active'` from `claw.symbols`.
- On every WS message:
  - If `is_finished == false` → IGNORE (we only persist closed bars).
  - If `is_finished == true` → `UPSERT INTO claw.futures_5m
    (symbol, ts, open, high, low, close, volume, quote_volume)
    ON CONFLICT (symbol, ts) DO UPDATE SET ...`.
  - Stamp `lastMsgTs[symbol] = now()` regardless.

### 2. WS health monitor

- Tick every 10 seconds inside the same WS goroutine:
  - **Trigger A — silence**: if `now - lastAnyMsgTs > 5 minutes`,
    reconnect.
  - **Trigger B — sparseness**: if ≥ 80 % of subscribed symbols
    have `now - lastMsgTs[symbol] > 5 minutes`, reconnect.
- Reconnects use **exponential backoff**: 1 s → 2 s → 4 s → 8 s →
  16 s → 32 s → cap 60 s.  Counter resets to 1 s when the new
  connection successfully receives any message.
- After 50 consecutive failed reconnects (not implemented this
  round): log fatal and exit — process orchestrator restarts the
  service.  Out of scope for this change; for now we keep
  retrying forever.

### 3. New gap monitor (`internal/ingest/gapmon/`)

- New goroutine.  Tick every **2 minutes**.
- For each subscribed symbol, scan `claw.futures_5m` for missing
  `ts` slots in the last **30 minutes** (i.e. 6 expected 5m bars).
- For each gap, call the existing `api_fetcher.FetchOne(symbol, ts)`
  and INSERT the returned bar.
- WS data wins on first write; gap-monitor only ever fills empty
  slots (no overwrite of a bar already populated by WS).

### 4. `/healthz` enrichment

The existing `/healthz` endpoint gains four fields:

- `ws_connected: bool`
- `ws_last_msg_age_sec: int`
- `ws_silent_symbols_count: int`
- `ws_reconnects_total: int`

So an operator can curl `/healthz` to know data freshness without
opening logs.

### 5. Roll-up cron split out

The existing `aggregator` (5m → 15m/30m/1h/4h/1d roll-up) is
currently triggered as part of the boot S3 pipeline.  With WS
streaming new 5m rows continuously, we need the roll-up to run on
a schedule:

- New goroutine ticks every **5 minutes**.
- Calls the existing `aggregator.Aggregate(...)` over the last
  60 minutes for every active symbol.

## Capabilities

### New Capabilities

- `ws-realtime-ingest`: long-running WS subscription to Gate.io
  candlesticks, persisting closed bars + tracking per-sub
  freshness.
- `data-freshness-monitor`: periodic gap detection on the
  recent-bar window with REST-based repair, plus the connection
  health signals exposed via `/healthz`.

### Modified Capabilities

- `aggregator-bootstrap`: starts the WS ingester + gap monitor +
  roll-up cron alongside the existing S3 backfill (changed boot
  sequence).
- `gap-detection-repair`: gains a "recent window" mode that the
  new gap monitor invokes every 2 minutes (existing boot-time
  full-history mode unchanged).

## Impact

- **`data-aggregator` package layout**: 2 new packages
  (`internal/ingest/ws/`, `internal/ingest/gapmon/`).  Existing
  packages largely untouched; `cmd/server/main.go` orchestrates
  the new goroutines.
- **DB write pattern change**: `claw.futures_5m` gains a
  hot-write path (WS UPSERT every 5 minutes per symbol).  Existing
  unique constraint on `(symbol, ts)` is the conflict target;
  the table already supports it.
- **No schema migration** — the existing `claw.futures_5m`
  schema covers everything WS produces.
- **No frontend change** — desktop continues to read from
  `service-api`'s `/api/klines` endpoint.  Fresher data is
  transparent.
- **One new external dependency**: a Go WebSocket client.
  Tentative: `github.com/coder/websocket` (pure Go, well
  maintained, MIT) or `nhooyr.io/websocket` (its predecessor).
- **Telemetry**: 4 new `/healthz` fields; no Prometheus yet.
- **Out of scope this round**: per-symbol resubscription on
  per-symbol staleness (we only do connection-wide reconnect),
  REST-based finality verification (T4 plan c), permanent-failure
  fallback to REST polling.
