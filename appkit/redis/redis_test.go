package redis

import (
	"context"
	"testing"

	"github.com/karma-git/appkit-go/appkit/config"
)

func TestLoadConfigAndReadinessBeforeStart(t *testing.T) {
	env := map[string]string{
		"REDIS_ADDR":      "127.0.0.1:6379",
		"REDIS_DB":        "2",
		"REDIS_POOL_SIZE": "32",
	}
	l := config.NewLoaderWithLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})
	cfg := LoadConfig(l)
	if err := l.Err(); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Addr != "127.0.0.1:6379" || cfg.DB != 2 || cfg.PoolSize != 32 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	c := NewClient(cfg)
	if err := c.Ready(context.Background()); err == nil {
		t.Fatal("expected Ready to fail before Start")
	}
}
