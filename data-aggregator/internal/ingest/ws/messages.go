package ws

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/janespace-ai/claw-trader/data-aggregator/internal/model"
)

// gateMessage is the v4 USDT-futures WebSocket envelope.  Multiple
// channels share this shape; we only care about
// `futures.candlesticks` updates here.
type gateMessage struct {
	Time    int64           `json:"time"`
	Channel string          `json:"channel"`
	Event   string          `json:"event"`
	Result  json.RawMessage `json:"result"`
}

// gateCandlestick is one item inside the `result` array on a
// `futures.candlesticks` update event.  Field types match Gate's
// docs (numerics arrive as STRINGS) — see
// https://www.gate.io/docs/developers/futures/ws/en/#candlesticks-channel
type gateCandlestick struct {
	Timestamp string `json:"t"` // bar open time, unix sec as string
	Volume    string `json:"v"` // contract volume
	Close     string `json:"c"`
	High      string `json:"h"`
	Low       string `json:"l"`
	Open      string `json:"o"`
	N         string `json:"n"`           // "<interval>_<contract>" e.g. "5m_BTC_USDT"
	Finish    bool   `json:"finish"`      // true when bar has closed
	Amount    string `json:"a,omitempty"` // quote-volume; not always present
}

// BarUpdate is the typed, parsed view of one candlestick frame.
type BarUpdate struct {
	Symbol     string
	Interval   string
	Ts         time.Time
	Open       float64
	High       float64
	Low        float64
	Close      float64
	Volume     float64 // base volume
	QuoteVol   *float64
	IsFinished bool
}

// ToCandlestick maps the WS update to the storage model the rest of
// the pipeline already understands.
func (b BarUpdate) ToCandlestick() model.Candlestick {
	return model.Candlestick{
		Ts:          b.Ts,
		Symbol:      b.Symbol,
		Open:        b.Open,
		High:        b.High,
		Low:         b.Low,
		Close:       b.Close,
		Volume:      b.Volume,
		QuoteVolume: b.QuoteVol,
	}
}

// parseUpdate extracts BarUpdate slices from a raw WS frame.  Returns
// nil/empty when the message isn't a candlesticks update (e.g. a
// subscribe-ack) — caller should treat that as a no-op, not an error.
func parseUpdate(payload []byte) ([]BarUpdate, error) {
	var msg gateMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		return nil, fmt.Errorf("decode envelope: %w", err)
	}
	if msg.Channel != "futures.candlesticks" || msg.Event != "update" {
		return nil, nil
	}

	var bars []gateCandlestick
	if err := json.Unmarshal(msg.Result, &bars); err != nil {
		// Some events return a single object instead of an array.
		var single gateCandlestick
		if e2 := json.Unmarshal(msg.Result, &single); e2 != nil {
			return nil, fmt.Errorf("decode result: %w", err)
		}
		bars = []gateCandlestick{single}
	}

	out := make([]BarUpdate, 0, len(bars))
	for _, b := range bars {
		interval, symbol, ok := splitN(b.N)
		if !ok {
			continue
		}
		ts, err := strconv.ParseInt(b.Timestamp, 10, 64)
		if err != nil {
			continue
		}
		open, _ := strconv.ParseFloat(b.Open, 64)
		high, _ := strconv.ParseFloat(b.High, 64)
		low, _ := strconv.ParseFloat(b.Low, 64)
		closeP, _ := strconv.ParseFloat(b.Close, 64)
		volume, _ := strconv.ParseFloat(b.Volume, 64)
		var quote *float64
		if b.Amount != "" {
			if qv, err := strconv.ParseFloat(b.Amount, 64); err == nil {
				quote = &qv
			}
		}
		out = append(out, BarUpdate{
			Symbol:     symbol,
			Interval:   interval,
			Ts:         time.Unix(ts, 0).UTC(),
			Open:       open,
			High:       high,
			Low:        low,
			Close:      closeP,
			Volume:     volume,
			QuoteVol:   quote,
			IsFinished: b.Finish,
		})
	}
	return out, nil
}

// splitN parses Gate's `n` field, format `"<interval>_<symbol>"`
// where the symbol itself contains underscores (e.g. "5m_BTC_USDT").
// Returns (interval, symbol, true) on success.
func splitN(n string) (string, string, bool) {
	idx := strings.IndexByte(n, '_')
	if idx <= 0 || idx >= len(n)-1 {
		return "", "", false
	}
	return n[:idx], n[idx+1:], true
}
