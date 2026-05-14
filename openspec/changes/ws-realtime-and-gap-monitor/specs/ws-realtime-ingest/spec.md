# ws-realtime-ingest

## Purpose

Long-running WebSocket subscription to Gate.io's
`futures.candlesticks 5m` channel that persists every CLOSED 5m bar
into `claw.futures_5m`.  Combined with `data-freshness-monitor`,
this is what keeps the aggregator's database current after boot
finishes.

## ADDED Requirements

### Requirement: WS Connects to Gate.io and Subscribes to Active Symbols

The aggregator SHALL open a WebSocket connection to
`wss://fx-ws.gateio.ws/v4/ws/usdt` on startup and subscribe to the
`futures.candlesticks` channel at the `5m` period for every symbol
in `claw.symbols` matching `rank IS NOT NULL AND status = 'active'`.

#### Scenario: Boot

- **WHEN** the data-aggregator process starts and `store.New +
  Migrate` complete
- **THEN** within 5 seconds it SHALL open a WebSocket to the Gate.io
  futures-USDT endpoint
- **AND**  send subscribe frames covering every active-rank symbol
  at the 5m interval
- **AND**  log `[ws] connected, subscribing to N symbols` where N
  is the subscription count.

### Requirement: Persist Only Closed Bars

The WS handler SHALL ignore messages where `is_finished == false`
and persist (UPSERT) only on the final-event of each bar.

#### Scenario: In-progress bar update arrives

- **GIVEN** a WS message for BTC_USDT with `is_finished: false,
  c: 67500`
- **THEN** the handler MUST NOT touch the database
- **AND**  it SHALL still update `lastMsgTs[BTC_USDT] = now()`
  for health tracking.

#### Scenario: Final bar arrives

- **GIVEN** a WS message with `is_finished: true, ts: T, c: 67700,
  ...`
- **THEN** the handler SHALL execute
  `INSERT INTO claw.futures_5m (symbol, ts, open, high, low, close,
  volume, quote_volume) VALUES (...) ON CONFLICT (symbol, ts) DO
  UPDATE SET ...`
- **AND**  log a periodic summary of bars persisted (e.g. once per
  minute: `[ws] persisted N closed bars`).

### Requirement: Per-Symbol Last-Message Timestamp Tracking

The WS handler SHALL maintain an in-memory map
`lastMsgTs[symbol]: int (unix sec)` updated on every received WS
message regardless of `is_finished`.  This map is used by the
health monitor and exposed via `/healthz`.

#### Scenario: Any WS message updates the map

- **GIVEN** the handler receives any candlesticks message for
  symbol S
- **THEN** `lastMsgTs[S]` SHALL be set to the current wall-clock
  unix-second timestamp.

### Requirement: Reconnect on Connection Silence

The WS goroutine SHALL run a 10-second ticker that checks the
overall connection liveness.  If `now - lastAnyMsgTs > 5 minutes`,
the connection SHALL be torn down and re-established.

#### Scenario: No messages for 6 minutes

- **GIVEN** the WS connection is open but `lastAnyMsgTs` is
  6 minutes in the past
- **WHEN** the next 10-second health tick fires
- **THEN** the ingester SHALL close the current WS, increment
  `reconnects_total`, and start a fresh connection following the
  exponential-backoff schedule.

### Requirement: Reconnect on Subscription Sparseness

The 10-second health tick SHALL also count silent subscriptions:
`silent = count(s where now - lastMsgTs[s] > 5 minutes)`.  If
`silent >= 0.8 × len(subscriptions)`, the connection SHALL be
reconnected.

#### Scenario: 80 % of subs are silent

- **GIVEN** 250 active subscriptions, of which 200 have not
  received a message in 5+ minutes
- **WHEN** the health tick fires
- **THEN** the ingester SHALL reconnect (same path as the silence
  trigger).

### Requirement: Exponential Backoff on Reconnect

Reconnect attempts SHALL follow exponential backoff: 1s, 2s, 4s,
8s, 16s, 32s, 60s (cap).  The counter SHALL reset to 1s after the
first message is received over a successfully-opened connection.

#### Scenario: Repeated reconnects

- **GIVEN** four consecutive reconnect attempts have failed
- **WHEN** the fifth attempt is initiated
- **THEN** the wait before the fifth attempt SHALL be 16 seconds
  (1 → 2 → 4 → 8 → 16).

#### Scenario: Reconnect succeeds and stays healthy

- **GIVEN** the backoff counter is at 16 s
- **WHEN** a reconnect succeeds AND the new connection receives at
  least one message
- **THEN** the backoff counter SHALL reset to 1 s for any future
  reconnect.
