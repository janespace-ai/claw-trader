package ws

import (
	"testing"
	"time"
)

func TestState_MarkAndCount(t *testing.T) {
	s := NewState(3)
	s.SetSubsCount(3)
	now := time.Now().Unix()
	s.MarkMessage("BTC_USDT", now)
	s.MarkMessage("ETH_USDT", now-10)
	s.MarkMessage("DOGE_USDT", now-1000) // very old

	// Anything older than 100 seconds is silent.
	cutoff := now - 100
	silent := s.SilentSymbolsCount(cutoff)
	if silent != 1 {
		t.Errorf("silent count: got %d, want 1 (DOGE)", silent)
	}
}

func TestState_SilentIncludesNeverSeen(t *testing.T) {
	s := NewState(5)
	s.SetSubsCount(5)
	now := time.Now().Unix()
	s.MarkMessage("BTC_USDT", now) // only 1 of 5 ever marked

	// 4 subscriptions never received any message — those count as silent.
	silent := s.SilentSymbolsCount(now - 1)
	if silent != 4 {
		t.Errorf("silent count: got %d, want 4 (4 never-seen)", silent)
	}
}

func TestState_Snapshot(t *testing.T) {
	s := NewState(2)
	s.SetSubsCount(2)
	s.SetConnected(true)
	s.IncrementReconnects()
	s.IncrementReconnects()
	now := time.Now().Unix()
	// In production MarkMessage is always called with time.Now().Unix()
	// (wall clock at the moment a frame is processed).  Order it so
	// the stale entry is set FIRST then the fresh one — that matches
	// reality (an old per-symbol entry that hasn't been refreshed).
	s.MarkMessage("ETH_USDT", now-2000)
	s.MarkMessage("BTC_USDT", now)

	snap := s.Snapshot(5 * time.Minute)
	if !snap.Connected {
		t.Error("Connected should be true")
	}
	if snap.ReconnectsTotal != 2 {
		t.Errorf("Reconnects: got %d, want 2", snap.ReconnectsTotal)
	}
	// LastMsgAge should be small (just marked BTC).
	if snap.LastMsgAgeSec > 5 {
		t.Errorf("LastMsgAge: got %ds, want < 5s", snap.LastMsgAgeSec)
	}
	// ETH is silent (last msg 2000s ago, threshold 300s).
	if snap.SilentSymbolsCount != 1 {
		t.Errorf("Silent count: got %d, want 1", snap.SilentSymbolsCount)
	}
}
