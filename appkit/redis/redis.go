// Package redis manages a plaintext Redis or Valkey client with OpenTelemetry instrumentation.
package redis

import (
	"context"
	"fmt"
	"sync"

	"github.com/karma-git/appkit-go/appkit/config"
	"github.com/karma-git/appkit-go/appkit/internal/background"
	"github.com/redis/go-redis/extra/redisotel/v9"
	goredis "github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// Config configures a plaintext Redis / Valkey client. It has no TLS option.
// PoolSize sets the go-redis base pool size, not a hard socket limit.
type Config struct {
	Addr           string
	Password       string
	DB             int
	PoolSize       int
	TracerProvider trace.TracerProvider
	MeterProvider  metric.MeterProvider
}

// LoadConfig loads Redis configuration from environment variables
// (REDIS_ADDR, REDIS_PASSWORD / REDIS_PASSWORD_FILE, REDIS_DB, REDIS_POOL_SIZE).
func LoadConfig(l *config.Loader) Config {
	cfg := Config{
		Addr:     l.RequiredString("REDIS_ADDR"),
		Password: l.Secret("REDIS_PASSWORD", ""),
		DB:       l.Int("REDIS_DB", 0),
		PoolSize: l.Int("REDIS_POOL_SIZE", 20),
	}
	if cfg.DB < 0 {
		l.Errorf("REDIS_DB must be non-negative")
	}
	if cfg.PoolSize <= 0 {
		l.Errorf("REDIS_POOL_SIZE must be positive")
	}
	return cfg
}

// Client wraps a go-redis client with OpenTelemetry instrumentation and appkit lifecycle hooks.
type Client struct {
	cfg         Config
	mu          sync.RWMutex
	rdb         *goredis.Client
	metricsDone chan struct{}
}

// NewClient creates a Redis Client. Call Start to connect and verify connectivity.
func NewClient(cfg Config) *Client {
	return &Client{cfg: cfg}
}

func (c *Client) Name() string { return "redis" }

// Raw returns the underlying *redis.Client (nil before Start and after Stop).
func (c *Client) Raw() *goredis.Client {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rdb
}

func (c *Client) Start(ctx context.Context) error {
	if c.cfg.Addr == "" {
		return fmt.Errorf("redis: Addr is empty")
	}
	if c.cfg.DB < 0 || c.cfg.PoolSize < 0 {
		return fmt.Errorf("redis: DB and PoolSize must be non-negative")
	}
	rdb := goredis.NewClient(&goredis.Options{
		Addr:                  c.cfg.Addr,
		Password:              c.cfg.Password,
		DB:                    c.cfg.DB,
		PoolSize:              c.cfg.PoolSize,
		ContextTimeoutEnabled: true,
	})

	traceOpts := []redisotel.TracingOption{redisotel.WithDBStatement(false)}
	if c.cfg.TracerProvider != nil {
		traceOpts = append(traceOpts, redisotel.WithTracerProvider(c.cfg.TracerProvider))
	}
	if err := redisotel.InstrumentTracing(rdb, traceOpts...); err != nil {
		_ = rdb.Close()
		return fmt.Errorf("redis: instrument tracing: %w", err)
	}

	// Unregister pool callbacks without shutting down the borrowed provider.
	metricsDone := make(chan struct{})
	metricOpts := []redisotel.MetricsOption{redisotel.WithCloseChan(metricsDone)}
	if c.cfg.MeterProvider != nil {
		metricOpts = append(metricOpts, redisotel.WithMeterProvider(c.cfg.MeterProvider))
	}
	if err := redisotel.InstrumentMetrics(rdb, metricOpts...); err != nil {
		close(metricsDone)
		_ = rdb.Close()
		return fmt.Errorf("redis: instrument metrics: %w", err)
	}

	if err := rdb.Ping(ctx).Err(); err != nil {
		close(metricsDone)
		_ = rdb.Close()
		return fmt.Errorf("redis: ping: %w", err)
	}

	c.mu.Lock()
	if c.rdb != nil {
		c.mu.Unlock()
		close(metricsDone)
		_ = rdb.Close()
		return fmt.Errorf("redis: client already started")
	}
	c.rdb, c.metricsDone = rdb, metricsDone
	c.mu.Unlock()
	return nil
}

func (c *Client) Stop(ctx context.Context) error {
	c.mu.Lock()
	rdb, metricsDone := c.rdb, c.metricsDone
	c.rdb, c.metricsDone = nil, nil
	c.mu.Unlock()
	if rdb != nil {
		close(metricsDone)
		return background.Close(ctx, rdb.Close)
	}
	return nil
}

func (c *Client) Ready(ctx context.Context) error {
	rdb := c.Raw()
	if rdb == nil {
		return fmt.Errorf("redis client not started")
	}
	return rdb.Ping(ctx).Err()
}
