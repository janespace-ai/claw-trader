# gap-detection-repair (delta)

## ADDED Requirements

### Requirement: Recent-Window Mode Reuses Existing Repair

The existing gap detector + repairer SHALL gain a "recent window"
mode used by the new `data-freshness-monitor`.  The detection
algorithm is the same (compute expected `ts` series minus actual
present rows); only the window size and call cadence differ:

- Existing **boot mode**: scans the entire backfilled history,
  fills via REST.
- New **recent mode**: scans the last 30 minutes, fills via REST,
  uses `INSERT ... ON CONFLICT DO NOTHING` to avoid clobbering
  WS-written bars.

Both modes share the underlying detection + repair plumbing in
`internal/gap/`.

#### Scenario: Recent-mode invocation from gap monitor

- **WHEN** `data-freshness-monitor`'s 2-minute tick fires
- **THEN** the monitor SHALL call into the gap detector with
  `windowStart = now - 30min, windowEnd = now`
- **AND**  for any returned missing slot, repair SHALL use
  `INSERT ... ON CONFLICT DO NOTHING` (whereas boot mode is
  permitted to use plain INSERT or upsert depending on context).

#### Scenario: Boot mode unchanged

- **WHEN** `RunBoot` invokes the gap detector after S3 backfill
- **THEN** detection + repair SHALL behave identically to today —
  no observable change for the boot path.
