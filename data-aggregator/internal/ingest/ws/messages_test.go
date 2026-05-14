package ws

import (
	"testing"
)

const sampleCandlestickFrame = `{
  "time": 1730000005,
  "channel": "futures.candlesticks",
  "event": "update",
  "result": [
    {
      "t": "1730000000",
      "v": "1234.5",
      "c": "67500.50",
      "h": "67520.10",
      "l": "67480.00",
      "o": "67490.00",
      "n": "5m_BTC_USDT",
      "finish": false,
      "a": "83271234.99"
    },
    {
      "t": "1729999700",
      "v": "987.0",
      "c": "67410.00",
      "h": "67455.00",
      "l": "67390.00",
      "o": "67450.00",
      "n": "5m_BTC_USDT",
      "finish": true,
      "a": "66555432.10"
    }
  ]
}`

func TestParseUpdate_TwoBars(t *testing.T) {
	bars, err := parseUpdate([]byte(sampleCandlestickFrame))
	if err != nil {
		t.Fatalf("parse err: %v", err)
	}
	if len(bars) != 2 {
		t.Fatalf("got %d bars, want 2", len(bars))
	}
	if bars[0].Symbol != "BTC_USDT" || bars[0].Interval != "5m" {
		t.Errorf("bar 0: %+v", bars[0])
	}
	if bars[0].IsFinished {
		t.Error("bar 0 should be in-progress")
	}
	if !bars[1].IsFinished {
		t.Error("bar 1 should be finished")
	}
	if bars[0].Close != 67500.50 {
		t.Errorf("bar 0 close: got %v", bars[0].Close)
	}
	if bars[1].QuoteVol == nil || *bars[1].QuoteVol != 66555432.10 {
		t.Errorf("bar 1 QuoteVol: %v", bars[1].QuoteVol)
	}
}

func TestParseUpdate_NonCandlesticksFrame(t *testing.T) {
	subAck := `{"time":1,"channel":"futures.candlesticks","event":"subscribe","result":{"status":"success"}}`
	bars, err := parseUpdate([]byte(subAck))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if bars != nil {
		t.Errorf("expected nil bars for non-update event, got %d", len(bars))
	}
}

func TestSplitN(t *testing.T) {
	cases := []struct {
		in              string
		wantInt, wantSym string
		wantOk           bool
	}{
		{"5m_BTC_USDT", "5m", "BTC_USDT", true},
		{"1h_DOGE_USDT", "1h", "DOGE_USDT", true},
		{"5m_X", "5m", "X", true},
		{"_BTC", "", "", false},
		{"5m_", "", "", false},
		{"badformat", "", "", false},
	}
	for _, c := range cases {
		gotInt, gotSym, gotOk := splitN(c.in)
		if gotOk != c.wantOk || gotInt != c.wantInt || gotSym != c.wantSym {
			t.Errorf("splitN(%q): got (%q, %q, %v); want (%q, %q, %v)",
				c.in, gotInt, gotSym, gotOk, c.wantInt, c.wantSym, c.wantOk)
		}
	}
}
