package ws

import "time"

// Backoff implements the exponential-backoff schedule defined in
// design.md D3:  initial → 2× each failure → cap.  Resets to initial
// after the first message arrives over a successfully-opened
// connection (caller invokes Reset()).
type Backoff struct {
	initial time.Duration
	cap     time.Duration
	current time.Duration
}

// NewBackoff returns a Backoff sized by config.
func NewBackoff(initial, cap time.Duration) *Backoff {
	return &Backoff{initial: initial, cap: cap, current: initial}
}

// Next returns the wait duration for the NEXT attempt and advances
// the schedule (so each call doubles until cap).  First call after
// construction (or Reset) returns the initial value.
func (b *Backoff) Next() time.Duration {
	d := b.current
	next := b.current * 2
	if next > b.cap {
		next = b.cap
	}
	b.current = next
	return d
}

// Reset rewinds to the initial wait — call when a fresh connection
// proves itself healthy (received first message).
func (b *Backoff) Reset() { b.current = b.initial }
