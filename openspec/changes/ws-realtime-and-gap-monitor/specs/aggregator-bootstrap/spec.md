# aggregator-bootstrap (delta)

## ADDED Requirements

### Requirement: Boot Starts WS Ingester + Gap Monitor + Roll-up Cron in Parallel

After `store.New + Migrate` complete, the aggregator process SHALL
start three additional long-running goroutines IN PARALLEL with the
existing `RunBoot` (S3 backfill + REST gap-fill):

- **WSIngester** — see capability `ws-realtime-ingest`.
- **GapMonitor** — see capability `data-freshness-monitor`.
- **RollupCron** — every 5 minutes, calls
  `aggregator.AggregateRange(symbol, fromTs=now-1h, toTs=now)` for
  every active symbol, derived from the existing roll-up logic.

#### Scenario: Boot launches all loops

- **WHEN** `cmd/server/main.go` runs and reaches the post-Migrate
  point
- **THEN** within 5 seconds the process SHALL have:
  - `RunBoot` (existing) executing in its goroutine
  - `WSIngester` executing in a new goroutine
  - `GapMonitor` executing in a new goroutine
  - `RollupCron` executing in a new goroutine
- **AND**  the HTTP `/healthz` server SHALL still be reachable
  (none of the new goroutines block startup).

### Requirement: Roll-up Cron Cadence + Window

The roll-up cron SHALL tick every **5 minutes** and call
`aggregator.AggregateRange` for each active symbol over the window
`[now - 60 min, now]`.  Each call is idempotent — re-aggregating a
range that's already aggregated is a no-op.

#### Scenario: Roll-up tick

- **WHEN** 5 minutes have elapsed since the last roll-up tick
- **THEN** the cron SHALL iterate every active symbol and invoke
  `aggregator.AggregateRange(symbol, now-60min, now)`
- **AND**  log a brief summary
  (e.g. `[rollup] aggregated 250 symbols`).
