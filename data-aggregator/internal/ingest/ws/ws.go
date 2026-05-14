// Package ws implements the Gate.io futures-candlesticks WebSocket
// ingester.  See spec capability `ws-realtime-ingest`.
package ws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/coder/websocket"

	"github.com/janespace-ai/claw-trader/data-aggregator/internal/config"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/store"
)

// Ingester is the long-running WS subscriber.  Implements ingest.Loop.
type Ingester struct {
	cfg      config.RealtimeConfig
	market   string // "futures"
	store    *store.Store
	symbols  []string
	state    *State
}

// NewIngester wires deps.
func NewIngester(cfg config.RealtimeConfig, market string, st *store.Store, symbols []string) *Ingester {
	return &Ingester{
		cfg:     cfg,
		market:  market,
		store:   st,
		symbols: symbols,
		state:   NewState(len(symbols)),
	}
}

func (i *Ingester) Name() string  { return "ws" }
func (i *Ingester) State() *State { return i.state }

// Start runs the dial → handle-messages → reconnect outer loop until
// ctx is cancelled.
func (i *Ingester) Start(ctx context.Context) error {
	if len(i.symbols) == 0 {
		log.Printf("[ws] no symbols to subscribe; ingester idle")
		<-ctx.Done()
		return nil
	}
	backoff := NewBackoff(
		time.Duration(i.cfg.BackoffInitialSec)*time.Second,
		time.Duration(i.cfg.BackoffCapSec)*time.Second,
	)
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		if err := i.connectAndServe(ctx, backoff); err != nil {
			log.Printf("[ws] session ended: %v", err)
		}
		i.state.SetConnected(false)
		wait := backoff.Next()
		log.Printf("[ws] reconnect in %s", wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// connectAndServe opens one WS connection, subscribes, then reads
// frames until either ctx cancels, the connection breaks, or the
// health monitor signals reconnect.
func (i *Ingester) connectAndServe(ctx context.Context, backoff *Backoff) error {
	dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
	defer dialCancel()
	conn, _, err := websocket.Dial(dialCtx, i.cfg.WSURL, nil)
	if err != nil {
		i.state.IncrementReconnects()
		return fmt.Errorf("dial: %w", err)
	}
	// Generous read limit — Gate frames stay well under 64KB.
	conn.SetReadLimit(1 << 20)
	defer conn.Close(websocket.StatusNormalClosure, "bye")

	// Subscribe to every (symbol × interval) up-front.  Gate's
	// futures-candlesticks subscribe payload accepts an array of
	// "<interval>_<contract>" strings.
	if err := i.subscribe(ctx, conn); err != nil {
		i.state.IncrementReconnects()
		return fmt.Errorf("subscribe: %w", err)
	}
	i.state.SetSubsCount(len(i.symbols))
	log.Printf("[ws] connected, subscribing to %d symbols at %s", len(i.symbols), i.cfg.WSSubscribeInterval)

	// First-message detector → backoff reset.
	firstMsgSeen := false

	// Health monitor — runs in a child goroutine, sends on chReconnect
	// when the connection should be torn down.
	chReconnect := make(chan string, 1)
	innerCtx, innerCancel := context.WithCancel(ctx)
	defer innerCancel()
	go i.healthLoop(innerCtx, chReconnect)

	for {
		select {
		case reason := <-chReconnect:
			i.state.IncrementReconnects()
			return fmt.Errorf("health: %s", reason)
		case <-ctx.Done():
			return nil
		default:
		}

		// Read one frame with a short deadline so we can poll the
		// reconnect channel + ctx promptly.
		readCtx, readCancel := context.WithTimeout(ctx, 5*time.Second)
		_, payload, err := conn.Read(readCtx)
		readCancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				continue // poll again
			}
			return fmt.Errorf("read: %w", err)
		}
		if !firstMsgSeen {
			firstMsgSeen = true
			i.state.SetConnected(true)
			backoff.Reset()
			log.Printf("[ws] received first message")
		}
		i.handleFrame(ctx, payload)
	}
}

// subscribe sends one or more subscribe frames covering every symbol.
// Gate accepts either one big payload or many small ones; we send
// one to keep things simple (well within their max payload size at
// 250 symbols).
func (i *Ingester) subscribe(ctx context.Context, conn *websocket.Conn) error {
	payloads := make([]string, 0, len(i.symbols))
	for _, sym := range i.symbols {
		payloads = append(payloads, i.cfg.WSSubscribeInterval+"_"+sym)
	}
	frame := map[string]any{
		"time":    time.Now().Unix(),
		"channel": "futures.candlesticks",
		"event":   "subscribe",
		"payload": payloads,
	}
	body, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(wctx, websocket.MessageText, body)
}

// handleFrame parses one WS frame and writes to DB if it carries a
// closed-bar event.  In-progress (is_finished=false) updates are
// bookkeeping only.
func (i *Ingester) handleFrame(ctx context.Context, payload []byte) {
	bars, err := parseUpdate(payload)
	if err != nil {
		log.Printf("[ws] parse error: %v", err)
		return
	}
	now := time.Now().Unix()
	for _, b := range bars {
		i.state.MarkMessage(b.Symbol, now)
		if !b.IsFinished {
			continue
		}
		// Write closed bars only — see design.md D1.
		if err := i.store.UpsertCandle(ctx, i.market, b.Interval, b.ToCandlestick()); err != nil {
			log.Printf("[ws] upsert %s %s: %v", b.Symbol, b.Ts.Format(time.RFC3339), err)
		}
	}
}
