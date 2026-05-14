package ws

import (
	"testing"
	"time"
)

func TestBackoff_Schedule(t *testing.T) {
	b := NewBackoff(1*time.Second, 60*time.Second)
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 60}
	for i, w := range want {
		got := b.Next()
		expected := time.Duration(w) * time.Second
		if got != expected {
			t.Errorf("attempt %d: got %v, want %v", i, got, expected)
		}
	}
}

func TestBackoff_Reset(t *testing.T) {
	b := NewBackoff(1*time.Second, 60*time.Second)
	b.Next()
	b.Next()
	b.Next() // current should now be 8s
	b.Reset()
	if got := b.Next(); got != 1*time.Second {
		t.Errorf("after reset: got %v, want 1s", got)
	}
}

func TestBackoff_CapHonored(t *testing.T) {
	b := NewBackoff(2*time.Second, 8*time.Second)
	b.Next() // 2
	b.Next() // 4
	b.Next() // 8 (cap)
	if got := b.Next(); got != 8*time.Second {
		t.Errorf("at cap: got %v, want 8s", got)
	}
}
