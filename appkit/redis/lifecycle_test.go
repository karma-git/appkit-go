package redis

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/karma-git/appkit-go/appkit/config"
	goredis "github.com/redis/go-redis/v9"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRedisLifecycle(t *testing.T) {
	s := miniredis.RunT(t)
	password := rand.Text()
	s.RequireAuth(password)
	checkRedis(t, s.Addr(), password)
}

func TestRedisIntegration(t *testing.T) {
	addr := os.Getenv("APPKIT_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set APPKIT_TEST_REDIS_ADDR and APPKIT_TEST_REDIS_PASSWORD for a disposable Redis")
	}
	password := os.Getenv("APPKIT_TEST_REDIS_PASSWORD")
	if password == "" {
		t.Fatal("APPKIT_TEST_REDIS_PASSWORD is required")
	}
	checkRedis(t, addr, password)
}

func checkRedis(t *testing.T, addr, password string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	wrong := rand.Text()
	bad := NewClient(Config{Addr: addr, Password: wrong})
	if err := bad.Start(ctx); err == nil || !strings.Contains(err.Error(), "WRONGPASS") ||
		strings.Contains(err.Error(), wrong) || bad.Raw() != nil {
		t.Fatal("expected a safe authentication failure and no live client")
	}
	check(bad.Stop(ctx))

	c := NewClient(Config{Addr: addr, Password: password, DB: 2, PoolSize: 1})
	check(c.Start(ctx))
	defer c.Stop(ctx)
	raw := c.Raw()
	if err := c.Start(ctx); err == nil || c.Raw() != raw {
		t.Fatal("duplicate start replaced the live connection pool")
	}
	if opt := raw.Options(); opt.PoolSize != 1 || opt.PoolTimeout <= 0 || opt.DialTimeout <= 0 ||
		opt.ReadTimeout <= 0 || opt.WriteTimeout <= 0 || opt.TLSConfig != nil {
		t.Fatal("unexpected pool, timeout or transport settings")
	}
	key := rand.Text()
	check(raw.Set(ctx, key, "selected", time.Minute).Err())
	observer := goredis.NewClient(&goredis.Options{Addr: addr, Password: password})
	defer observer.Close()
	if err := observer.Get(ctx, key).Err(); !errors.Is(err, goredis.Nil) {
		t.Fatal("write leaked into DB 0")
	}
	conn := observer.Conn()
	defer conn.Close()
	check(conn.Select(ctx, 2).Err())
	if v, err := conn.Get(ctx, key).Result(); err != nil || v != "selected" {
		t.Fatal("missing write in DB 2")
	}
	check(conn.Del(ctx, key).Err())

	// Hold the only ordinary connection while a readiness probe waits.
	held := raw.Conn()
	defer held.Close()
	check(held.Ping(ctx).Err())
	short, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	if err := c.Ready(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("saturated pool: %v", err)
	}
	check(held.Close())
	check(c.Ready(ctx))

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { _ = c.Ready(ctx) })
	}
	check(c.Stop(ctx))
	wg.Wait()
	check(c.Stop(ctx))
	if c.Raw() != nil || c.Ready(ctx) == nil || raw.Ping(ctx).Err() == nil {
		t.Fatal("client still available after Stop")
	}
}

func TestPingRecovery(t *testing.T) {
	s := miniredis.RunT(t)
	c := NewClient(Config{Addr: s.Addr()})
	ctx := t.Context()
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer c.Stop(ctx)
	s.SetError("ERR unavailable")
	if err := c.Ready(ctx); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("failed ping: %v", err)
	}
	// Leave PING unanswered to exercise a deadline on an active socket.
	s.Server().SetPreHook(func(_ *server.Peer, cmd string, _ ...string) bool {
		return strings.EqualFold(cmd, "ping")
	})
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := c.Ready(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked ping: %v", err)
	}
	s.SetError("")
	if err := c.Ready(ctx); err != nil {
		t.Fatalf("ping after recovery: %v", err)
	}
}

func TestRedisProviders(t *testing.T) {
	s := miniredis.RunT(t)
	ctx := t.Context()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer mp.Shutdown(ctx)
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	defer tp.Shutdown(ctx)
	active := func() bool {
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(ctx, &rm); err != nil {
			t.Fatal(err)
		}
		for _, scope := range rm.ScopeMetrics {
			for _, m := range scope.Metrics {
				if m.Name == "db.client.connections.idle.max" {
					return true
				}
			}
		}
		return false
	}
	// Reuse both providers after a failed start and a normal stop.
	for i := range 3 {
		c := NewClient(Config{Addr: s.Addr(), MeterProvider: mp, TracerProvider: tp})
		if i == 0 {
			s.SetError("ERR offline")
			if err := c.Start(ctx); err == nil {
				t.Fatal("unexpected startup success")
			}
			s.SetError("")
		} else {
			before := len(rec.Ended())
			if err := c.Start(ctx); err != nil {
				t.Fatal(err)
			}
			value := rand.Text()
			if err := c.Raw().Set(ctx, "key", value, 0).Err(); err != nil {
				t.Fatal(err)
			}
			if !active() || len(rec.Ended()) == before {
				t.Fatal("injected providers inactive")
			}
			for _, span := range rec.Ended()[before:] {
				if strings.Contains(fmt.Sprint(span.Attributes()), value) {
					t.Fatal("Redis value exposed in span")
				}
			}
			if err := c.Stop(ctx); err != nil {
				t.Fatal(err)
			}
		}
		// redisotel unregisters observable callbacks asynchronously.
		for deadline := time.Now().Add(time.Second); active(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("stale pool callback")
			}
		}
	}
}

func TestRedisLimits(t *testing.T) {
	env := map[string]string{"REDIS_DB": "-1", "REDIS_POOL_SIZE": "0"}
	l := config.NewLoaderWithLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	LoadConfig(l)
	for _, field := range []string{"REDIS_ADDR", "REDIS_DB", "REDIS_POOL_SIZE"} {
		if l.Err() == nil || !strings.Contains(l.Err().Error(), field) {
			t.Errorf("missing diagnostic for %s", field)
		}
	}
}
