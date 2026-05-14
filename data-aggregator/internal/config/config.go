package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config is the root application configuration.
type Config struct {
	Server     ServerConfig     `yaml:"server"`
	Database   DatabaseConfig   `yaml:"database"`
	Gateio     GateioConfig     `yaml:"gateio"`
	Sync       SyncConfig       `yaml:"sync"`
	Gap        GapConfig        `yaml:"gap"`
	Realtime   RealtimeConfig   `yaml:"realtime"`
	GapMonitor GapMonitorConfig `yaml:"gap_monitor"`
	Rollup     RollupConfig     `yaml:"rollup"`
}

type ServerConfig struct {
	Address string `yaml:"address"`
	Port    int    `yaml:"port"`
}

type DatabaseConfig struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	User     string `yaml:"user"`
	Password string `yaml:"password"`
	Name     string `yaml:"name"`
	Schema   string `yaml:"schema"`
	MaxConns int    `yaml:"max_conns"`
	MinConns int    `yaml:"min_conns"`
}

// DSN returns a libpq-compatible DSN usable with pgx.
func (d DatabaseConfig) DSN() string {
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable",
		d.User, d.Password, d.Host, d.Port, d.Name)
}

type GateioConfig struct {
	S3BaseURL         string `yaml:"s3_base_url"`
	S3PathTemplate    string `yaml:"s3_path_template"`
	APIBaseURL        string `yaml:"api_base_url"`
	TickersEndpoint   string `yaml:"tickers_endpoint"`
	CandlesEndpoint   string `yaml:"candles_endpoint"`
	RateLimitPerSec   int    `yaml:"rate_limit_per_sec"`
	RequestTimeoutSec int    `yaml:"request_timeout_sec"`
}

type SyncConfig struct {
	TopSymbols          int      `yaml:"top_symbols"`
	Concurrency         int      `yaml:"concurrency"`
	MaxRetry            int      `yaml:"max_retry"`
	RetryBackoffSec     int      `yaml:"retry_backoff_sec"`
	S3Intervals         []string `yaml:"s3_intervals"`
	AggregatedIntervals []string `yaml:"aggregated_intervals"`
	APIIntervals        []string `yaml:"api_intervals"`
	MonthsBack          int      `yaml:"months_back"`
}

type GapConfig struct {
	ThresholdMultiplier float64           `yaml:"threshold_multiplier"`
	MaxRetryPerGap      int               `yaml:"max_retry_per_gap"`
	SkipOnFailure       bool              `yaml:"skip_on_failure"`
	MaxGapAgeDays       int               `yaml:"max_gap_age_days"`
	MinCompleteness     float64           `yaml:"min_completeness"`
	ExcludedSymbols     []string          `yaml:"excluded_symbols"`
	ExcludedRanges      []ExcludedRange   `yaml:"excluded_ranges"`
}

type ExcludedRange struct {
	Symbol string `yaml:"symbol"`
	From   string `yaml:"from"`
	To     string `yaml:"to"`
	Reason string `yaml:"reason"`
}

// RealtimeConfig — WebSocket-driven realtime ingest (added by
// ws-realtime-and-gap-monitor change).  Defaults applied in
// Validate(); YAML is purely override.
type RealtimeConfig struct {
	WSURL                     string  `yaml:"ws_url"`
	WSSubscribeInterval       string  `yaml:"ws_subscribe_interval"`
	HealthCheckPeriodSec      int     `yaml:"health_check_period_sec"`
	SilenceReconnectSec       int     `yaml:"silence_reconnect_sec"`
	SparsenessReconnectPct    float64 `yaml:"sparseness_reconnect_pct"`
	SparsenessSymbolWindowSec int     `yaml:"sparseness_symbol_window_sec"`
	BackoffInitialSec         int     `yaml:"backoff_initial_sec"`
	BackoffCapSec             int     `yaml:"backoff_cap_sec"`
}

// GapMonitorConfig — periodic recent-window gap scan + REST repair.
type GapMonitorConfig struct {
	TickPeriodSec       int `yaml:"tick_period_sec"`
	ScanWindowSec       int `yaml:"scan_window_sec"`
	PerSymbolThrottleMs int `yaml:"per_symbol_throttle_ms"`
}

// RollupConfig — periodic 5m → higher-interval roll-up cron.
type RollupConfig struct {
	TickPeriodSec int `yaml:"tick_period_sec"`
	ScanWindowSec int `yaml:"scan_window_sec"`
}

// Load reads YAML from path then applies environment variable overrides.
// Environment override format: DATA_AGGREGATOR_<SECTION>_<KEY> (e.g. DATA_AGGREGATOR_DATABASE_HOST).
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	cfg := &Config{}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	applyEnvOverrides(cfg)

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	return cfg, nil
}

func applyEnvOverrides(cfg *Config) {
	if v := os.Getenv("DATA_AGGREGATOR_DATABASE_HOST"); v != "" {
		cfg.Database.Host = v
	}
	if v := os.Getenv("DATA_AGGREGATOR_DATABASE_PORT"); v != "" {
		if p, err := strconv.Atoi(v); err == nil {
			cfg.Database.Port = p
		}
	}
	if v := os.Getenv("DATA_AGGREGATOR_DATABASE_USER"); v != "" {
		cfg.Database.User = v
	}
	if v := os.Getenv("DATA_AGGREGATOR_DATABASE_PASSWORD"); v != "" {
		cfg.Database.Password = v
	}
	if v := os.Getenv("DATA_AGGREGATOR_DATABASE_NAME"); v != "" {
		cfg.Database.Name = v
	}
	if v := os.Getenv("DATA_AGGREGATOR_SERVER_ADDRESS"); v != "" {
		cfg.Server.Address = v
	}
	if v := os.Getenv("DATA_AGGREGATOR_SERVER_PORT"); v != "" {
		if p, err := strconv.Atoi(v); err == nil {
			cfg.Server.Port = p
		}
	}
	// Sync tuning overrides — useful for local-dev compose to shrink
	// the backfill from "production: 12 months / top 300" to e.g.
	// "local: 2 months / top 200" without editing the YAML.
	if v := os.Getenv("DATA_AGGREGATOR_SYNC_TOP_SYMBOLS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Sync.TopSymbols = n
		}
	}
	if v := os.Getenv("DATA_AGGREGATOR_SYNC_MONTHS_BACK"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Sync.MonthsBack = n
		}
	}
}

// Validate checks that required fields are populated.
func (c *Config) Validate() error {
	var missing []string
	if c.Database.Host == "" {
		missing = append(missing, "database.host")
	}
	if c.Database.User == "" {
		missing = append(missing, "database.user")
	}
	if c.Database.Name == "" {
		missing = append(missing, "database.name")
	}
	if c.Database.Schema == "" {
		c.Database.Schema = "claw"
	}
	if c.Gateio.S3BaseURL == "" {
		missing = append(missing, "gateio.s3_base_url")
	}
	if c.Gateio.APIBaseURL == "" {
		missing = append(missing, "gateio.api_base_url")
	}
	if c.Sync.Concurrency <= 0 {
		c.Sync.Concurrency = 50
	}
	if c.Gateio.RateLimitPerSec <= 0 {
		c.Gateio.RateLimitPerSec = 180
	}
	if c.Gateio.RequestTimeoutSec <= 0 {
		c.Gateio.RequestTimeoutSec = 30
	}

	// Realtime defaults — see design.md D2/D3 for rationale.
	if c.Realtime.WSURL == "" {
		c.Realtime.WSURL = "wss://fx-ws.gateio.ws/v4/ws/usdt"
	}
	if c.Realtime.WSSubscribeInterval == "" {
		c.Realtime.WSSubscribeInterval = "5m"
	}
	if c.Realtime.HealthCheckPeriodSec <= 0 {
		c.Realtime.HealthCheckPeriodSec = 10
	}
	if c.Realtime.SilenceReconnectSec <= 0 {
		c.Realtime.SilenceReconnectSec = 300 // 5 min
	}
	if c.Realtime.SparsenessReconnectPct <= 0 {
		c.Realtime.SparsenessReconnectPct = 0.8
	}
	if c.Realtime.SparsenessSymbolWindowSec <= 0 {
		c.Realtime.SparsenessSymbolWindowSec = 300 // 5 min
	}
	if c.Realtime.BackoffInitialSec <= 0 {
		c.Realtime.BackoffInitialSec = 1
	}
	if c.Realtime.BackoffCapSec <= 0 {
		c.Realtime.BackoffCapSec = 60
	}
	// Gap monitor defaults.
	if c.GapMonitor.TickPeriodSec <= 0 {
		c.GapMonitor.TickPeriodSec = 120 // 2 min
	}
	if c.GapMonitor.ScanWindowSec <= 0 {
		c.GapMonitor.ScanWindowSec = 1800 // 30 min
	}
	if c.GapMonitor.PerSymbolThrottleMs <= 0 {
		// 500 ms — at top-200 a full scan completes in ~100s, well
		// inside the 2-min tick.  The earlier 5s setting turned each
		// scan into a 16-minute serial walk and starved subsequent
		// ticks (no gapmon log lines for first 16 min after boot).
		// REST rate-limiter at the fetcher level still caps overall RPS.
		c.GapMonitor.PerSymbolThrottleMs = 500
	}
	// Rollup cron defaults.
	if c.Rollup.TickPeriodSec <= 0 {
		c.Rollup.TickPeriodSec = 300 // 5 min
	}
	if c.Rollup.ScanWindowSec <= 0 {
		c.Rollup.ScanWindowSec = 3600 // 60 min
	}

	if len(missing) > 0 {
		return fmt.Errorf("missing required config: %s", strings.Join(missing, ", "))
	}
	return nil
}
