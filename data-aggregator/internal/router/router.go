package router

import (
	"context"
	"net/http"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
)

// WSStatus is the freshness/health snapshot exposed via /healthz.
// Populated from the WS ingester's atomic state on each request.
type WSStatus struct {
	Connected          bool  `json:"connected"`
	LastMsgAgeSec      int64 `json:"last_msg_age_sec"`
	SilentSymbolsCount int   `json:"silent_symbols_count"`
	ReconnectsTotal    int64 `json:"reconnects_total"`
}

// WSStatusFn returns the current WS state.  Provided by the orchestrator
// (cmd/server/main.go) so router doesn't depend on the ws package.
type WSStatusFn func() WSStatus

// Register wires the minimal HTTP surface onto the given Hertz server.
//
// data-aggregator is a headless worker: it runs its sync pipeline on boot and
// does not expose business APIs to the frontend. The only route kept is a
// liveness probe (now enriched with `ws.*` fields).  The server is expected
// to bind to 127.0.0.1 (see config).
//
// `wsStatus` may be nil — useful for tests / pre-WS deployments.  When nil,
// the response omits the `ws` key.
func Register(h *server.Hertz, wsStatus WSStatusFn) {
	h.GET("/healthz", func(ctx context.Context, c *app.RequestContext) {
		body := map[string]any{"status": "ok"}
		if wsStatus != nil {
			body["ws"] = wsStatus()
		}
		c.JSON(http.StatusOK, body)
	})
}
