package httpserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const loopback = "127.0.0.1:0"

func newServer(t *testing.T, name string, h http.Handler) *Server {
	t.Helper()
	s, err := NewServer(ServerConfig{Name: name, Addr: loopback, Handler: h})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := s.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestServerConfig(t *testing.T) {
	h := http.NotFoundHandler()
	for _, cfg := range []ServerConfig{
		{Handler: h},
		{Addr: loopback}, // Never inherit http.DefaultServeMux.
		{Addr: loopback, Handler: h, ReadHeaderTimeout: -1},
		{Addr: loopback, Handler: h, ReadTimeout: -1},
		{Addr: loopback, Handler: h, WriteTimeout: -1},
		{Addr: loopback, Handler: h, IdleTimeout: -1},
	} {
		if _, err := NewServer(cfg); err == nil {
			t.Errorf("accepted invalid config %+v", cfg)
		}
	}
	s := newServer(t, "", h)
	if s.Name() != "http" || s.Addr() != loopback || s.server.ReadHeaderTimeout != 5*time.Second ||
		s.server.ReadTimeout != 30*time.Second || s.server.WriteTimeout != 30*time.Second || s.server.IdleTimeout != time.Minute {
		t.Fatal("unexpected defaults")
	}
	custom, err := NewServer(ServerConfig{
		Name: "public", Addr: loopback, Handler: h,
		ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second,
		WriteTimeout: 3 * time.Second, IdleTimeout: 4 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if custom.Name() != "public" || custom.server.ReadHeaderTimeout != time.Second ||
		custom.server.ReadTimeout != 2*time.Second || custom.server.WriteTimeout != 3*time.Second || custom.server.IdleTimeout != 4*time.Second {
		t.Fatal("ignored custom settings")
	}
}

func TestStandaloneLifecycle(t *testing.T) {
	ctx := t.Context()
	s := newServer(t, "public", http.NotFoundHandler())
	done := s.Done()
	if s.Ready(ctx) == nil || s.Err() != nil {
		t.Fatal("unexpected initial state")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Start(canceled); !errors.Is(err, context.Canceled) || s.Ready(ctx) == nil {
		t.Fatalf("canceled start = %v", err)
	}
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Ready(ctx); err != nil || s.Addr() == loopback {
		t.Fatalf("ready = %v, address = %s", err, s.Addr())
	}
	if err := s.Start(ctx); err == nil {
		t.Fatal("accepted duplicate start")
	}
	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	default:
		t.Fatal("Stop returned before Serve exited")
	}
	if s.Done() != done || s.Ready(ctx) == nil || s.Err() != nil {
		t.Fatalf("unexpected state after Stop, err = %v", s.Err())
	}
	if err := s.Start(ctx); err == nil {
		t.Fatal("accepted restart")
	}
}

func TestConcurrentLifecycle(t *testing.T) {
	s := newServer(t, "", http.NotFoundHandler())
	ctx := t.Context()
	var wg sync.WaitGroup
	var starts atomic.Int32
	for range 8 {
		wg.Go(func() {
			if err := s.Start(ctx); err == nil {
				starts.Add(1)
			}
			_ = s.Ready(ctx)
			_ = s.Addr()
			_ = s.Err()
		})
		wg.Go(func() {
			if err := s.Stop(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if starts.Load() > 1 || s.Ready(ctx) == nil || s.Err() != nil {
		t.Fatalf("starts = %d, ready = %v, err = %v", starts.Load(), s.Ready(ctx), s.Err())
	}
}

func TestListenerIsolation(t *testing.T) {
	routes := []struct{ name, path string }{
		{"public", "/products"},
		{"internal", "/callback"},
		{"admin", "/readyz"},
	}
	var calls atomic.Int32
	var servers []*Server
	for _, route := range routes {
		mux := http.NewServeMux()
		mux.HandleFunc("GET "+route.path, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			fmt.Fprint(w, route.name)
		})
		// A matched public 404 must never dispatch to another listener.
		mux.HandleFunc("GET /shared", func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("X-Owner", route.name)
			if route.name == "public" {
				w.WriteHeader(http.StatusNotFound)
			}
			fmt.Fprint(w, route.name)
		})
		s := newServer(t, route.name, mux)
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		servers = append(servers, s)
	}

	client := &http.Client{Timeout: 3 * time.Second}
	for i, s := range servers {
		check := func(method, path string, status int, wantCalls int32) {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), method, "http://"+s.Addr()+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			before := calls.Load()
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if got := calls.Load() - before; res.StatusCode != status || got != wantCalls {
				t.Errorf("%s %s %s: status=%d calls=%d, want %d and %d", s.Name(), method, path, res.StatusCode, got, status, wantCalls)
			}
			if wantCalls > 0 && string(body) != s.Name() {
				t.Errorf("%s %s: unexpected response %q", s.Name(), path, body)
			}
			if path == "/shared" && res.Header.Get("X-Owner") != s.Name() {
				t.Errorf("%s: lost handler headers", s.Name())
			}
		}
		for j, route := range routes {
			if i == j {
				check("GET", route.path, http.StatusOK, 1)
				check("POST", route.path, http.StatusMethodNotAllowed, 0)
			} else {
				check("GET", route.path, http.StatusNotFound, 0)
			}
		}
		check("GET", "/unknown", http.StatusNotFound, 0)
		if s.Name() == "public" {
			check("GET", "/shared", http.StatusNotFound, 1)
		} else {
			check("GET", "/shared", http.StatusOK, 1)
		}
	}
}
