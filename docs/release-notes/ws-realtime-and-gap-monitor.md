# Release: WS Realtime + Gap Monitor (`data-aggregator`)

Turns the `data-aggregator` service from a one-shot batch job into a
continuously-fresh data source.

## TL;DR

Three new long-running loops added to the aggregator:

1. **WS ingester** — subscribes to Gate.io's `futures.candlesticks 5m`
   channel for every active symbol, persists each closed bar via
   UPSERT.
2. **Gap monitor** — every 2 minutes scans the last 30 min for missing
   5m bars and fills via REST (without overwriting WS-written rows).
3. **Roll-up cron** — every 5 minutes re-aggregates 5m → 15m / 30m /
   1h / 4h / 1d for the last hour so derived hypertables stay current.

Plus `/healthz` now exposes:
```json
{
  "status": "ok",
  "ws": {
    "connected": true,
    "last_msg_age_sec": 4,
    "silent_symbols_count": 0,
    "reconnects_total": 3
  }
}
```

## What changed

### Continuous ingest mode

The aggregator's `cmd/server/main.go` now starts FOUR things in
parallel after `store + migrate`:

- The existing **boot pipeline** (`SyncService.RunBoot` — S3 backfill +
  REST gap-fill).
- **WS ingester** (`internal/ingest/ws/`).
- **Gap monitor** (`internal/ingest/gapmon/`).
- **Roll-up cron** (`internal/ingest/rollup/`).

Each loop is panic-recovered so a crash in one doesn't take down the
others (operator restart still required for permanent failures).

### WS ingester — design summary

| Concern | Decision |
|---|---|
| Library | `github.com/coder/websocket` v1.x (Apache 2.0) |
| Endpoint | `wss://fx-ws.gateio.ws/v4/ws/usdt` |
| Subscriptions | one per active symbol at the configured 5m interval |
| Write granularity | closed bars only (`is_finished == true`) → UPSERT |
| Reconnect — silence | 5 min without any message |
| Reconnect — sparseness | ≥ 80 % of subs silent for ≥ 5 min |
| Backoff | 1 s → 2 s → 4 s → 8 s → 16 s → 32 s → 60 s (cap), reset on first message |
| Per-symbol `last_msg_ts` | tracked in memory, drives sparseness check + `/healthz` |

### Gap monitor — design summary

| Concern | Decision |
|---|---|
| Tick cadence | every 2 minutes |
| Scan window | last 30 minutes |
| Detection | server-side `generate_series ... EXCEPT` query per symbol |
| Repair | REST `FetchRange` + `INSERT ... ON CONFLICT DO NOTHING` |
| Throttle | 5 s between symbols (recovery from outage spreads over many ticks) |

WS data wins.  Gap monitor never overwrites a WS-written bar.

### Roll-up cron — design summary

`aggregator.Aggregate` has been extended to handle 1h / 4h / 1d in
addition to the existing 15m / 30m.  All five derived intervals are
re-rolled from 5m every 5 min over the last 60 min.  Idempotent —
existing `ON CONFLICT DO NOTHING` makes re-runs safe.

### Config additions

`config.yaml` gains three new sections (all optional — sensible
defaults applied in `Validate`):

```yaml
realtime:
  ws_url: "wss://fx-ws.gateio.ws/v4/ws/usdt"
  ws_subscribe_interval: "5m"
  health_check_period_sec: 10
  silence_reconnect_sec: 300
  sparseness_reconnect_pct: 0.8
  sparseness_symbol_window_sec: 300
  backoff_initial_sec: 1
  backoff_cap_sec: 60

gap_monitor:
  tick_period_sec: 120
  scan_window_sec: 1800
  per_symbol_throttle_ms: 5000

rollup:
  tick_period_sec: 300
  scan_window_sec: 3600
```

### `/healthz` enrichment

The endpoint stays at `GET /healthz` and still returns 200 OK.  The
response body adds a `ws` sub-object with the four fields above.
Operators can curl it from the VM to check at a glance whether real
data is flowing:

```
ws.connected = true                 ← WS goroutine has an open conn AND has received any message
ws.last_msg_age_sec < 30            ← messages flowing
ws.silent_symbols_count = 0         ← every sub is fresh
ws.reconnects_total                 ← cumulative reconnect attempts since boot
```

## Out of scope

- Per-symbol resubscribe on per-symbol staleness (only connection-wide
  reconnect).  Add later if pilot reveals symbol-level outages.
- REST-based finality verification of WS-written bars (accepted: WS
  may write a slightly-off close if its final push is dropped).
- Permanent-failure escalation — we keep retrying with backoff
  forever; operator restart for hard failures.
- Periodic refresh of the symbol list (new listings need a process
  restart to pick up).
- Prometheus metrics export (`/healthz` ws fields are sufficient for
  v1).

## Verification

```bash
# 1) Build + tests
cd data-aggregator
go build ./...        # ✅ clean
go vet ./...          # ✅ clean
go test ./internal/ingest/... ./cmd/...    # ✅ pass

# 2) Rebuild + deploy on the VM
docker compose build data-aggregator
docker compose up -d data-aggregator

# 3) Watch the new log streams (~10 min)
docker logs -f $(docker ps -q --filter name=aggregator) | grep -E "\[ws\]|\[gapmon\]|\[rollup\]"

# Expected pattern within 30 seconds of boot:
#   [ws] connected, subscribing to N symbols at 5m
#   [ws] received first message
# Then every 2 min:    [gapmon] scanned N symbols, 0 gaps
# Then every 5 min:    [rollup] aggregated 5 intervals

# 4) Health endpoint
curl -s http://localhost:8081/healthz | python3 -m json.tool
# Expected:
#   "ws": { "connected": true, "last_msg_age_sec": <small>,
#           "silent_symbols_count": 0, "reconnects_total": 0 }
```

## Migration

No DB schema change.  Pure code addition.  Rollback: revert the
merge.  No downstream service (service-api, desktop) requires any
change — they continue to read from the same hypertables, just with
fresher data.
