package ws

import (
	"sync"
	"sync/atomic"
	"time"
)

// State is the shared mutable view of the WS ingester's runtime
// status.  Read by the health ticker and the /healthz endpoint;
// written by the message handler and the connect/reconnect loop.
//
// Each field is protected by its own primitive (atomics for counters,
// a mutex for the per-symbol map) — no single big lock — so the hot
// onMessage path stays cheap.
type State struct {
	connected         atomic.Bool
	lastAnyMsgTs      atomic.Int64 // unix sec
	reconnectsTotal   atomic.Int64

	mu          sync.RWMutex
	lastMsgTs   map[string]int64 // symbol → unix sec of last message
	subsCount   int              // total subscriptions
}

// NewState constructs an empty State sized for the expected
// subscription count.
func NewState(expectedSubs int) *State {
	return &State{
		lastMsgTs: make(map[string]int64, expectedSubs),
	}
}

// SetConnected flags the connection as up (true) or torn down (false).
func (s *State) SetConnected(v bool)        { s.connected.Store(v) }
func (s *State) Connected() bool            { return s.connected.Load() }

// IncrementReconnects bumps the cumulative reconnect counter.
func (s *State) IncrementReconnects()       { s.reconnectsTotal.Add(1) }
func (s *State) Reconnects() int64          { return s.reconnectsTotal.Load() }

// SetSubsCount records how many symbols we successfully subscribed to.
// Used as the denominator for the sparseness check.
func (s *State) SetSubsCount(n int) {
	s.mu.Lock()
	s.subsCount = n
	s.mu.Unlock()
}

// SubsCount returns the current subscription count.
func (s *State) SubsCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.subsCount
}

// MarkMessage records that the WS just received a message for `symbol`.
// Hot-path; called once per WS frame.  Updates both the global
// last-any-msg timestamp (atomic) and the per-symbol map (mutex).
func (s *State) MarkMessage(symbol string, nowSec int64) {
	s.lastAnyMsgTs.Store(nowSec)
	s.mu.Lock()
	s.lastMsgTs[symbol] = nowSec
	s.mu.Unlock()
}

// LastAnyMsgTs returns the unix sec when any message was last received,
// or 0 if no message has ever arrived.
func (s *State) LastAnyMsgTs() int64 { return s.lastAnyMsgTs.Load() }

// SilentSymbolsCount counts subscriptions whose lastMsgTs is older
// than `olderThan` (an absolute unix sec).  Cheap O(N) over the map.
func (s *State) SilentSymbolsCount(olderThan int64) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	silent := 0
	for _, ts := range s.lastMsgTs {
		if ts < olderThan {
			silent++
		}
	}
	// Subscriptions that have NEVER received a message: count subscount - len(map).
	return silent + (s.subsCount - len(s.lastMsgTs))
}

// Snapshot returns a serialisable view used by /healthz.
type Snapshot struct {
	Connected           bool
	LastMsgAgeSec       int64
	SilentSymbolsCount  int
	ReconnectsTotal     int64
}

// Snapshot computes a consistent point-in-time view of the state for
// the /healthz handler.
func (s *State) Snapshot(silenceWindow time.Duration) Snapshot {
	now := time.Now().Unix()
	last := s.LastAnyMsgTs()
	age := int64(0)
	if last > 0 {
		age = now - last
	}
	cutoff := now - int64(silenceWindow.Seconds())
	return Snapshot{
		Connected:          s.Connected(),
		LastMsgAgeSec:      age,
		SilentSymbolsCount: s.SilentSymbolsCount(cutoff),
		ReconnectsTotal:    s.Reconnects(),
	}
}
