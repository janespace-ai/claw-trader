# Design — WS Realtime + Gap Monitor

## Context

`data-aggregator` is currently a one-shot batch process: boots, runs
S3 + REST backfill via `SyncService.RunBoot`, then idles awaiting
SIGTERM.  No realtime ingest, no scheduled gap-fill, no roll-up
cron.  Production symptom: chart's rightmost bar drifts arbitrarily
stale because nothing keeps the DB current after boot.

Gate.io exposes a public WebSocket (`wss://fx-ws.gateio.ws/v4/ws/usdt`)
with a `futures.candlesticks` channel that pushes a candle update
every ~1 second per subscribed pair, plus a final event when each
bar closes.  Subscribing to all ~250 active futures pairs at the 5m
period gives us the fresh-data primitive we need; everything else
(higher intervals, gap correctness, health monitoring) is built on
top.

## Goals / Non-Goals

**Goals:**
- After boot completes, K-line freshness for any active symbol is
  within one 5-minute interval of wall-clock.
- Connection or subscription failure is detected within 5 minutes
  and recovered automatically.
- Any missing bar that escapes WS (network blip, partial outage)
  is filled by the periodic gap monitor within 2-7 minutes.
- Higher-interval tables (15m / 30m / 1h / 4h / 1d) are kept fresh
  by a roll-up cron.
- An operator can curl `/healthz` and tell at a glance whether
  data is flowing.

**Non-Goals:**
- Realtime "in-progress bar" updates to the desktop chart (we only
  persist closed bars; sub-bar tick stream is out of scope).
- Per-symbol resubscription on per-symbol staleness (only
  connection-level reconnect).
- REST-based finality verification of every WS-written bar
  (accepted that final close may be off by ≤ 1 tick if Gate's
  final push is dropped — no UPDATE re-check after WS write).
- Process orchestration after permanent WS failure (we just keep
  retrying with backoff; supervised restart is out of scope).
- Prometheus metrics (4 fields on `/healthz` is enough for v1).

## Decisions

### D1: Write granularity — closed bars only

**Choice:** WS handler ignores every message where `is_finished ==
false` and only writes on the final-event of each bar.

**Rationale:**
- Cuts DB write rate from ~22 M UPSERTs/day to 72 K (5 m × 288 ×
  250).
- Avoids per-row hot-update bloat.
- Matches what the current schema and `aggregator` consumers
  expect (a row per closed bar).
- Trade-off: chart's rightmost (in-progress) bar lags 0–5 minutes.
  Acceptable per product (T1 = scheme a).

**Alternative considered:** Write every WS update.  Rejected
(write rate, bloat).  Or: in-memory current-bar with separate
endpoint.  Rejected for v1 (architecture cost too high).

### D2: Reconnect triggers

**Choice:** Two triggers fire reconnect, both checked every 10 s
inside the WS goroutine:

| Trigger | Condition |
|---|---|
| **Silence** | `now - lastAnyMsgTs > 5 min` |
| **Sparseness** | `count(s where now - lastMsgTs[s] > 5 min) >= 0.8 × subs.length` |

**Rationale:**
- Silence catches the dead-connection case (TCP ok but no
  heartbeats / data).
- Sparseness catches the partial-outage case (Gate is up, our
  conn is up, but Gate routed us to a degraded shard so most subs
  are stale).
- Threshold 80 % rather than absolute "200 silent symbols" so
  it scales with however many subs we have.
- 5 minutes covers Gate's 20–30 s heartbeat with a 10× margin —
  conservative, prevents reconnect storms during legitimate low
  activity.

**Trade-off:** Worst-case 5 minutes of stale data before
reconnect kicks in.  Acceptable for closed-bar use case (we're
already paying up to 5 min latency per D1).

### D3: Reconnect with exponential backoff

**Choice:**

```
1s → 2s → 4s → 8s → 16s → 32s → 60s (cap)
reset to 1s on next "first message after connect" event
```

**Rationale:**
- Standard exponential backoff prevents reconnect storms (Gate
  IP-bans aggressive reconnects: documented 5 attempts in 5 s
  triggers temporary block).
- Reset only on FIRST MESSAGE (not just TCP-connected) — proves
  the subscription is really live, not just an open socket.

**Permanent-failure handling:** for v1 we keep retrying forever.
Out of scope to escalate to fatal exit.

### D4: WS starts BEFORE S3 backfill completes

**Choice:** `cmd/server/main.go` starts WSIngester + GapMonitor +
RollupCron immediately after `store.New + Migrate`, in goroutines
parallel to `RunBoot`.

**Rationale:**
- Minimizes "data hole" window (S3 backfill can take hours; we
  don't want the chart's "today" empty for that long).
- WS writes new 5m bars (now), S3 writes old 5m bars (months
  ago).  Different TimescaleDB chunks, no lock contention.
- Boundary case: WS sees a freshly-closed bar that S3 hasn't
  written yet; `UPSERT` on `(symbol, ts)` resolves cleanly
  whichever order they land.

**Trade-off:** Boot DB load is higher (3 writers active
simultaneously).  Mitigation: monitor boot CPU/IO; if it spikes,
introduce a brief delay before WS starts (e.g., wait until
`symbol_service` finishes).

### D5: Gap monitor — 2 min cadence, 30 min window

**Choice:** Tick every 2 min.  For each active symbol, query
`SELECT generate_series ... EXCEPT SELECT ts FROM klines WHERE
ts >= now-30min AND symbol = $1`.  For each missing slot, call
`api_fetcher.FetchOne(symbol, ts)` and INSERT.

**Rationale:**
- 2 min is fast enough that a missed bar is filled before the
  desktop user notices (chart polls every 60 s).
- 30 min window covers 6 expected 5m bars — enough to catch a
  short outage without re-scanning hours of data every tick.
- Existing `api_fetcher` already knows how to fetch bars by
  range; reuse, don't reinvent.

**Trade-off:** REST traffic baseline = 0 in steady state (no
gaps detected).  Spike on outage recovery (potentially 250
symbols × 6 bars = 1500 fetches in one tick).  Mitigation:
per-symbol delay between fetches inside the gap-monitor loop.

### D6: WS data wins; gap monitor never overwrites

**Choice:** Gap monitor uses `INSERT ... ON CONFLICT DO NOTHING`
(not UPDATE).  WS uses `INSERT ... ON CONFLICT DO UPDATE` (the
WS final close is the most recent ground truth at write time).

**Rationale:**
- Avoids a race where gap-monitor REST fetch (could be slightly
  stale, since Gate's REST and WS systems sometimes lag each
  other by seconds) overwrites a WS-finalized bar.
- Matches T4 = scheme b: WS writes once, REST fills only empty.

### D7: Roll-up cron — 5 min cadence, 60 min window

**Choice:** A new goroutine runs `aggregator.AggregateRange(symbol,
fromTs=now-1h, toTs=now)` every 5 minutes for every active symbol.

**Rationale:**
- Existing `aggregator.Aggregate` is idempotent (re-running over a
  range that's already aggregated is a no-op).
- 60 min window is plenty: the longest interval we roll up to is
  1d, and a single tick handles "the most recent 1h's worth of 5m
  rows that need to be re-aggregated up the chain".
- 5 min cadence means a 5m bar is rolled up to its parent
  intervals within 0-5 min after it lands.  Acceptable.

**Trade-off:** For 250 symbols × 6 target intervals × every 5 min,
this is some load.  Aggregator is fast (pure SQL aggregate); should
not be a problem.

### D8: WS library choice — `github.com/coder/websocket`

**Choice:** Add `github.com/coder/websocket v1.x` (formerly
`nhooyr.io/websocket`).

**Rationale:**
- Pure Go, no cgo, no external WS server — runs in our binary.
- MIT license, clean modern API, context-aware.
- Actively maintained; project recently moved to the `coder` org
  with no breaking changes.
- Alternative `gorilla/websocket` is the historical default but
  archived; `coder/websocket` is the community successor.

### D9: `/healthz` shape

**Choice:** Add a JSON object on the existing `/healthz` response:

```json
{
  "ok": true,
  "ws": {
    "connected": true,
    "last_msg_age_sec": 4,
    "silent_symbols_count": 0,
    "reconnects_total": 3
  }
}
```

**Rationale:**
- Existing `/healthz` returns a flat shape; nesting `ws` keeps it
  organized and forward-compatible (we'll add `gap_monitor` and
  `rollup` blocks later).
- Numeric counters are cumulative across the process lifetime
  (matches Prometheus convention should we ever export there).

## Risks / Trade-offs

| Risk | Mitigation |
|------|------------|
| Gate WS subscription cap is undocumented; 250 subs on one connection might exceed it. | Sharding hook in WSIngester from day 1: `connect(symbols []string)` accepts a slice; topology of "1 conn for all" vs "2 conns of ~125 each" is just config.  Default 1 conn for v1; bump to 2 if Gate rejects. |
| Boot WS + S3 backfill + REST API gap-fill all hitting DB at once spikes IO. | Postgres handles UPSERT/INSERT comfortably at this scale.  Monitor; add 30 s startup delay for WS if needed. |
| WS final-event drop means our written close is one tick stale.  No re-validation in v1. | Out of scope per T4=b.  Document as known limitation; add finality check if pilot reveals problems. |
| Reconnect storms IP-banning us. | Exponential backoff caps at 60 s; reset only on first message (not socket-open) prevents tight loops on broken-but-accepting endpoints. |
| 200-silent-symbol detection could fire during legitimate low-volume periods (e.g. weekend deep-night for some pairs). | 80 % threshold is high enough that it requires near-total fleet silence.  If false positives happen, raise threshold. |
| New WS dep could break under future Go upgrades. | `coder/websocket` has been around since 2019, version-pinned in go.mod. |
| Permanent-failure (Gate WS down for hours) leaves us with no realtime data. | Gap monitor still runs and fills via REST — degraded but functional.  Process supervisor restart is operator's call. |

## Migration Plan

1. Land code on a branch.  Build verifies cleanly.
2. Deploy to VM:
   ```
   cd data-aggregator
   docker compose build data-aggregator
   docker compose up -d data-aggregator
   docker logs -f $(docker ps -q --filter name=aggregator) | grep -E "ws|gap|rollup"
   ```
3. Watch for ~10 minutes.  Expected log pattern:
   - `[ws] connected, subscribing to 250 symbols`
   - `[ws] received first message`
   - Every 5 min: `[ws] persisted N closed bars`
   - Every 2 min: `[gapmon] scanned, 0 gaps`
   - Every 5 min: `[rollup] aggregated 250 symbols`
4. Curl `/healthz` to confirm `ws.connected = true` and
   `last_msg_age_sec < 30`.
5. From desktop, observe chart's rightmost bar advances every
   5 min in real time.

**Rollback**: revert the merge.  No DB schema change, no
config change beyond Go binary.

## Open Questions

- **Scheduling: cron-style ticker or pgcron / external scheduler?**
  Tentative: in-process Go ticker.  Simpler, no extra infra.  Move
  to pg_cron if we ever shard data-aggregator into multiple replicas.
- **Should the gap monitor also re-run higher intervals?**  Tentative:
  no — RollupCron handles that.  Gap monitor only touches 5m.
- **Symbol list refresh: what if a new symbol is listed mid-day?**
  Out of scope.  Current `symbol_service` only refreshes on boot;
  a new symbol would need a process restart to pick up.  Future
  change can add a periodic symbol-list sync.
