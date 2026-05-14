# data-freshness-monitor

## Purpose

Periodic safety net that catches any 5-minute bar the WS ingester
missed, plus the operator-facing health surface
(`/healthz` + `ws_*` fields).  Detects holes by scanning the recent
window every 2 minutes and fills them via the existing REST
`api_fetcher` (without overwriting bars already populated by WS).

## ADDED Requirements

### Requirement: Periodic Recent-Window Gap Scan

The aggregator SHALL run a goroutine that ticks every **2 minutes**.
On each tick, for every active symbol, it SHALL detect missing 5m
slots in the last 30 minutes by computing the expected `ts` series
and subtracting what exists in `claw.futures_5m`.

#### Scenario: One missing 5m bar in the last 30 minutes

- **GIVEN** symbol BTC_USDT has all 5m bars from `now-30m` to
  `now` EXCEPT the bar at `now-15m`
- **WHEN** the next 2-minute monitor tick fires
- **THEN** the monitor SHALL identify exactly that one missing
  `ts` and queue it for repair.

#### Scenario: All bars present

- **GIVEN** every active symbol has all expected 5m bars in the
  last 30 minutes
- **WHEN** the monitor tick fires
- **THEN** zero repair calls SHALL be made
- **AND**  the monitor SHALL log a brief summary
  (e.g. `[gapmon] scanned, 0 gaps`).

### Requirement: REST Repair Without Overwriting

For each missing slot, the monitor SHALL call
`api_fetcher.FetchOne(symbol, ts)` and INSERT the returned bar
using `ON CONFLICT (symbol, ts) DO NOTHING`.  This protects WS
data from being overwritten by a slightly-stale REST fetch.

#### Scenario: Race with WS — REST fetched bar arrives after WS already wrote

- **GIVEN** the monitor identifies a missing bar at `ts=T` and
  starts a REST fetch
- **AND**  while the REST is in flight, a WS final event arrives
  for the same `(symbol, T)` and writes the row
- **WHEN** the REST response returns and the monitor attempts INSERT
- **THEN** the INSERT SHALL be a no-op due to ON CONFLICT DO
  NOTHING — the WS-written row is preserved.

### Requirement: Per-Symbol Throttle

The monitor SHALL limit REST fetches to no more than one per
symbol per 5 seconds (sleep between symbols within a tick).  This
prevents a recovery-from-outage tick from sending 1500 simultaneous
REST requests.

#### Scenario: Recovery from a 30-minute outage

- **GIVEN** WS has been disconnected for 30 minutes; on reconnect
  every active symbol has 6 missing bars
- **WHEN** the monitor tick fires after WS recovery
- **THEN** the monitor SHALL pace REST fetches at ≤ 1 per symbol
  per 5 seconds
- **AND**  the recovery SHALL complete over multiple ticks rather
  than a single burst.

### Requirement: /healthz Surfaces WS State

The aggregator's `/healthz` HTTP endpoint SHALL include a `ws`
sub-object with the following fields:

```
ws.connected: bool             — true when the WS goroutine has an open conn AND has received any message
ws.last_msg_age_sec: int       — seconds since last_any_msg_ts (0 when no message yet)
ws.silent_symbols_count: int   — count of subs where now - lastMsgTs[s] > 5 min
ws.reconnects_total: int       — cumulative reconnect attempts since process start
```

#### Scenario: Healthy WS

- **WHEN** `curl /healthz` is invoked while WS is connected and
  receiving messages every few seconds
- **THEN** the response SHALL include `"ws": { "connected": true,
  "last_msg_age_sec": <small>, "silent_symbols_count": 0,
  "reconnects_total": <N> }`.

#### Scenario: Disconnected

- **GIVEN** WS reconnects are in their backoff loop (no open conn)
- **WHEN** `curl /healthz` is invoked
- **THEN** the response SHALL include `"ws.connected": false`
- **AND**  `last_msg_age_sec` SHALL reflect time since the last
  successful message on any prior connection.
