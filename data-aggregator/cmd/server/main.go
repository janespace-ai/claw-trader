package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"

	"github.com/janespace-ai/claw-trader/data-aggregator/internal/aggregator"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/config"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/fetcher"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/ingest"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/ingest/gapmon"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/ingest/rollup"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/ingest/ws"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/router"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/service"
	"github.com/janespace-ai/claw-trader/data-aggregator/internal/store"
)

func main() {
	var configPath string
	flag.StringVar(&configPath, "config", "config.yaml", "path to config.yaml")
	flag.Parse()

	log.SetFlags(log.LstdFlags | log.Lmicroseconds | log.Lshortfile)
	log.Printf("data-aggregator starting (continuous-ingest mode)")

	// 1. Load config (YAML + env overrides).
	cfg, err := config.Load(configPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	log.Printf("config loaded: db=%s:%d bind=%s:%d",
		cfg.Database.Host, cfg.Database.Port, cfg.Server.Address, cfg.Server.Port)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 2. DB connection + migrations.
	st, err := store.New(ctx, cfg.Database)
	if err != nil {
		log.Fatalf("store init: %v", err)
	}
	defer st.Close()

	migCtx, migCancel := context.WithTimeout(ctx, 2*time.Minute)
	defer migCancel()
	if err := st.Migrate(migCtx); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	log.Printf("migrations applied")

	// 3. Refresh the symbol list SYNCHRONOUSLY before starting any of
	//    the long-running loops.  Otherwise WS reads whatever stale
	//    rows were left in `claw.symbols` from a prior boot (a fresh
	//    boot would see 0 symbols and WS would idle) — racing the
	//    sync service's symbol_service phase which fills it later.
	//    See bug from 2026-05-14 dogfood: WS subscribed to 2 stale
	//    symbols because the snapshot happened before the refresh.
	symSvcStandalone := service.NewSymbolService(cfg.Gateio, cfg.Sync.TopSymbols, st)
	refreshCtx, refreshCancel := context.WithTimeout(ctx, 30*time.Second)
	if _, err := symSvcStandalone.Refresh(refreshCtx); err != nil {
		log.Printf("symbol refresh failed: %v (proceeding with whatever's already in DB)", err)
	}
	refreshCancel()

	// 4. Existing boot orchestrator (S3 backfill + REST gap-fill).
	//    Note: RunBoot will ALSO call symbol refresh internally, which
	//    is now a fast no-op since we just did it.
	syncSvc := service.NewSyncService(*cfg, st)

	// 5. Realtime ingest pipeline.  Snapshot symbols AFTER the
	//    synchronous refresh above so WS subscribes to the full top-N.
	symbols, err := st.ActiveSymbols(ctx, "futures", cfg.Sync.TopSymbols)
	if err != nil {
		log.Printf("active symbols: %v (proceeding with empty universe — WS will be idle)", err)
	}
	symbolNames := make([]string, 0, len(symbols))
	for _, s := range symbols {
		symbolNames = append(symbolNames, s.Symbol)
	}
	log.Printf("realtime universe: %d active symbols", len(symbolNames))

	apiFetcher := fetcher.NewAPIFetcher(cfg.Gateio, cfg.Sync, st)
	agg := aggregator.New(st)

	wsIngester := ws.NewIngester(cfg.Realtime, "futures", st, symbolNames)
	gapMon := gapmon.NewMonitor(cfg.GapMonitor, "futures",
		cfg.Realtime.WSSubscribeInterval, st, apiFetcher, symbolNames)
	rollupCron := rollup.NewCron(cfg.Rollup, agg)

	// 5. Minimal HTTP server — /healthz now exposes ws.* fields.
	addr := fmt.Sprintf("%s:%d", cfg.Server.Address, cfg.Server.Port)
	h := server.New(
		server.WithHostPorts(addr),
		server.WithReadTimeout(30*time.Second),
		server.WithWriteTimeout(30*time.Second),
	)
	wsState := wsIngester.State()
	silenceWindow := time.Duration(cfg.Realtime.SilenceReconnectSec) * time.Second
	router.Register(h, func() router.WSStatus {
		s := wsState.Snapshot(silenceWindow)
		return router.WSStatus{
			Connected:          s.Connected,
			LastMsgAgeSec:      s.LastMsgAgeSec,
			SilentSymbolsCount: s.SilentSymbolsCount,
			ReconnectsTotal:    s.ReconnectsTotal,
		}
	})
	go func() {
		log.Printf("HTTP /healthz listening on %s", addr)
		h.Spin()
	}()

	// 6. Boot S3 + gap-fill + the three new continuous loops, all in
	//    parallel.  Each goroutine is panic-recovered so a crash in one
	//    loop doesn't take down the others (operator restart still
	//    needed for hard failures).
	taskID := syncSvc.RunBoot(ctx)
	log.Printf("boot pipeline started task=%s (running in background)", taskID)

	for _, loop := range []ingest.Loop{wsIngester, gapMon, rollupCron} {
		go runLoop(ctx, loop)
	}

	// 7. Wait for SIGTERM/SIGINT.  Cancelling ctx propagates to every
	//    goroutine which exits cleanly.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	log.Printf("received signal: %v, shutting down", sig)
	cancel()
	// Give loops a brief grace period to exit cleanly before we drop dpx
	// connections out from under them.
	time.Sleep(2 * time.Second)
}

// runLoop wraps a Loop's Start with panic-recover + a final exit log.
// Crashes in one ingest loop do not propagate to the others.
func runLoop(ctx context.Context, l ingest.Loop) {
	name := l.Name()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[%s] PANIC: %v\n%s", name, r, debug.Stack())
		}
	}()
	if err := l.Start(ctx); err != nil {
		log.Printf("[%s] exited with error: %v", name, err)
	} else {
		log.Printf("[%s] exited cleanly", name)
	}
}
