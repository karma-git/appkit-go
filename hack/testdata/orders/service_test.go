package orders

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/karma-git/appkit-go/appkit"
	"github.com/karma-git/appkit-go/appkit/config"
	"github.com/karma-git/appkit-go/appkit/obs"
)

func baseConfig(t *testing.T) config.Base {
	t.Helper()
	loader := config.NewLoaderWithLookup(func(key string) (string, bool) {
		value, ok := map[string]string{"SHUTDOWN_DELAY": "50ms", "SHUTDOWN_TIMEOUT": "12s"}[key]
		return value, ok
	})
	base := config.LoadBase(loader, "orders")
	must(t, loader.Err())
	const loopback = "127.0.0.1:0"
	base.HTTPAddr, base.HTTPInternalAddr, base.AdminAddr = loopback, loopback, loopback
	return base
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Always join RunCLI, including when a traffic assertion fails.
func serve(t *testing.T, app *appkit.App) (context.CancelFunc, func() error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	done := make(chan struct{})
	var result error
	go func() {
		defer close(done)
		result = app.RunCLI(ctx, []string{"serve"})
	}()
	wait := func() error {
		select {
		case <-done:
			return result
		case <-time.After(15 * time.Second):
			t.Fatal("shutdown timed out")
			return nil
		}
	}
	t.Cleanup(func() { cancel(); wait() })
	for {
		if err := app.Ready(ctx); !errors.Is(err, appkit.ErrStarting) {
			must(t, err)
			return cancel, wait
		}
		select {
		case <-done:
			t.Fatalf("startup failed: %v", result)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

type dependency struct {
	name       string
	log        *[]string
	startErr   error
	stopBudget time.Duration
}

func (d *dependency) Name() string { return d.name }
func (d *dependency) Start(context.Context) error {
	*d.log = append(*d.log, "start "+d.name)
	return d.startErr
}
func (d *dependency) Stop(ctx context.Context) error {
	*d.log = append(*d.log, "stop "+d.name)
	deadline, _ := ctx.Deadline()
	d.stopBudget = time.Until(deadline)
	return ctx.Err()
}

func TestStartupPolicy(t *testing.T) {
	offline := errors.New("offline")
	for _, tc := range []struct {
		name             string
		requiredExporter bool
		fail             string
		want             []string
	}{
		{"required exporter", true, "sdk", []string{"start sdk"}},
		{"optional exporter", false, "sdk", []string{"start sdk", "start store", "stop store"}},
		{"critical rollback", false, "store", []string{"start sdk", "start store", "stop sdk"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log []string
			sdk := &dependency{name: "sdk", log: &log}
			store := &dependency{name: "store", log: &log}
			if tc.fail == "sdk" {
				sdk.startErr = offline
			} else {
				store.startErr = offline
			}
			base := baseConfig(t)
			app := newApp(base, sdk, io.Discard)
			if tc.requiredExporter {
				// Register makes the exporter a critical dependency.
				app = appkit.New(appkit.Options{})
				app.Register(sdk)
			}
			servers, err := registerHTTP(app, base, store, http.NotFoundHandler(), http.NotFoundHandler())
			must(t, err)
			if tc.requiredExporter || tc.fail == "store" {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				if err := app.Run(ctx); !errors.Is(err, offline) || app.Ready(ctx) == nil {
					t.Fatalf("expected unready startup failure, got %v", err)
				}
			} else {
				cancel, wait := serve(t, app)
				ok, results := app.CheckReadiness(t.Context())
				if !ok || len(results) == 0 || !results[0].Optional || results[0].OK || results[0].Error != offline.Error() {
					t.Fatalf("missing degradation: %+v", results)
				}
				request(t, "http://"+servers.admin.Addr(), "GET", "/readyz", 200)
				cancel()
				must(t, wait())
			}
			if !slices.Equal(log, tc.want) {
				t.Fatalf("lifecycle %v, want %v", log, tc.want)
			}
		})
	}
}

type backgroundStore struct {
	*dependency
	done chan struct{}
	err  error
}

func (s *backgroundStore) Done() <-chan struct{} { return s.done }
func (s *backgroundStore) Err() error            { return s.err }

func TestTerminalFailure(t *testing.T) {
	var log []string
	app := newApp(baseConfig(t), &dependency{name: "sdk", log: &log}, io.Discard)
	store := &backgroundStore{&dependency{name: "store", log: &log}, make(chan struct{}), errors.New("lost store")}
	app.Register(store, &dependency{name: "api", log: &log})
	_, wait := serve(t, app)
	close(store.done)
	if err := wait(); !errors.Is(err, store.err) || !errors.Is(app.Ready(t.Context()), appkit.ErrShuttingDown) {
		t.Fatalf("lost critical exit: %v", err)
	}
	if !slices.Equal(log, []string{"start sdk", "start store", "start api", "stop api", "stop store", "stop sdk"}) {
		t.Fatalf("unexpected lifecycle %v", log)
	}
}

func TestReadinessAndGrace(t *testing.T) {
	base := baseConfig(t)
	var log []string
	app := newApp(base, &dependency{name: "sdk", log: &log}, io.Discard)
	store := &dependency{name: "store", log: &log}
	app.Register(store)

	// A serial probe would time out waiting for the second check to enter.
	var active atomic.Int32
	var arrivals atomic.Int32
	both := make(chan struct{})
	for _, name := range []string{"catalog", "pricing", "inventory"} {
		app.RegisterReadiness(name, func(ctx context.Context) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > time.Second {
				return errors.New("missing per-check budget")
			}
			defer active.Add(-1)
			if active.Add(1) > 2 {
				return errors.New("exceeded probe concurrency")
			}
			if arrivals.Add(1) == 2 {
				close(both)
			}
			select {
			case <-both:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}
	cancel, wait := serve(t, app)
	cancel()
	must(t, wait())
	// The stop budget must leave room for the delay and final SDK shutdown.
	if store.stopBudget <= 0 || store.stopBudget > base.ShutdownTimeout-base.ShutdownDelay-2*time.Second {
		t.Fatalf("store received %s of %s", store.stopBudget, base.ShutdownTimeout)
	}
}

func request(t *testing.T, url, method, path string, want int) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url+path, nil)
	must(t, err)
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	must(t, err)
	defer resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("%s %s%s returned %s, want %d", method, url, path, resp.Status, want)
	}
}

func TestTrafficAndDrain(t *testing.T) {
	base := baseConfig(t)
	var log []string
	store := &dependency{name: "store", log: &log}
	app := newApp(base, obs.NewTelemetry(obs.TelemetryConfig{ServiceName: base.ServiceName, SkipGlobals: true}), io.Discard)
	entered, release := make(chan struct{}), make(chan struct{})
	list := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("slow") {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(204)
	})
	callback := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(202) })
	servers, err := registerHTTP(app, base, store, list, callback)
	must(t, err)
	if !errors.Is(app.Ready(t.Context()), appkit.ErrStarting) {
		t.Fatal("ready before startup")
	}
	cancel, wait := serve(t, app)
	public, internal, admin := "http://"+servers.public.Addr(), "http://"+servers.internal.Addr(), "http://"+servers.admin.Addr()
	for _, tc := range []struct {
		url                   string
		list, callback, ready int
	}{
		{public, 204, 404, 404}, {internal, 404, 202, 404}, {admin, 404, 404, 200},
	} {
		request(t, tc.url, "GET", "/orders", tc.list)
		request(t, tc.url, "POST", "/callback", tc.callback)
		request(t, tc.url, "GET", "/readyz", tc.ready)
	}

	slow := make(chan error, 1)
	go func() {
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(public + "/orders?slow")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != 204 {
				err = errors.New(resp.Status)
			}
		}
		slow <- err
	}()
	select {
	case <-entered:
	case err := <-slow:
		t.Fatalf("slow request never entered: %v", err)
	}
	start := time.Now()
	cancel()
	if !errors.Is(app.Ready(t.Context()), appkit.ErrShuttingDown) {
		t.Fatal("still ready after cancellation")
	}
	// The public accept loop has exited but the request still owns the store.
	select {
	case <-servers.public.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("public listener still accepting")
	}
	if time.Since(start) < base.ShutdownDelay {
		t.Error("skipped drain delay")
	}
	request(t, admin, "GET", "/readyz", 503)
	close(release)
	must(t, <-slow)
	must(t, wait())
	if !slices.Equal(log, []string{"start store", "stop store"}) {
		t.Fatalf("store cleanup %v", log)
	}
}

type schema struct{ applied bool }

func (*schema) Name() string               { return "orders" }
func (s *schema) Up(context.Context) error { s.applied = true; return nil }
func (s *schema) Status(context.Context) (string, error) {
	if s.applied {
		return "applied", nil
	}
	return "pending", nil
}

func TestMigrationCLI(t *testing.T) {
	for _, requiredExporter := range []bool{true, false} {
		var log []string
		var stdout bytes.Buffer
		sdk := &dependency{name: "sdk", log: &log}
		app := newApp(baseConfig(t), sdk, &stdout)
		if requiredExporter {
			app = appkit.New(appkit.Options{Stdout: &stdout})
			app.Register(sdk)
		}
		app.Register(&dependency{name: "store", log: &log})
		app.RegisterMigrator(&schema{})
		for _, action := range []string{"status", "up", "up", "status"} {
			must(t, app.RunCLI(t.Context(), []string{"migrate", action}))
		}
		if stdout.String() != "=== orders ===\npending\n=== orders ===\napplied\n" || len(log) != 0 {
			t.Fatalf("requiredExporter=%v: output %q, lifecycle %v", requiredExporter, stdout.String(), log)
		}
	}
}
