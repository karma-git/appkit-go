package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/karma-git/appkit-go/appkit"
)

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for lifecycle event")
		var zero T
		return zero
	}
}

func runApp(t *testing.T, app *appkit.App) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	result := make(chan error, 1)
	go func() { result <- app.Run(ctx) }()
	for {
		err := app.Ready(ctx)
		if err == nil {
			return cancel, result
		}
		if !errors.Is(err, appkit.ErrStarting) {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			t.Fatalf("app exited during startup: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

func TestBindFailure(t *testing.T) {
	ln, err := net.Listen("tcp", loopback)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for _, policy := range []appkit.FailurePolicy{appkit.Critical, appkit.Optional} {
		s, err := NewServer(ServerConfig{Addr: ln.Addr().String(), Handler: http.NotFoundHandler()})
		if err != nil {
			t.Fatal(err)
		}
		app := appkit.New(appkit.Options{Signals: []os.Signal{}})
		app.RegisterWithPolicy(policy, s)
		if policy == appkit.Critical {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var cause *net.OpError
			if err := app.Run(ctx); !errors.As(err, &cause) || cause.Op != "listen" {
				t.Fatalf("bind failure = %v", err)
			}
		} else {
			cancel, result := runApp(t, app)
			assertDegraded(t, app, s)
			cancel()
			if err := receive(t, result); err != nil {
				t.Fatal(err)
			}
		}
		if s.Ready(t.Context()) == nil {
			t.Fatal("ready after bind failure")
		}
		select {
		case <-s.Done():
			t.Fatal("reported a background exit for a failed Start")
		default:
		}
	}
}

func assertDegraded(t *testing.T, app *appkit.App, failed *Server) {
	t.Helper()
	ok, checks := app.CheckReadiness(t.Context())
	if !ok || len(checks) == 0 || !checks[0].Optional || checks[0].OK || checks[0].Name != failed.Name() || checks[0].Error == "" {
		t.Fatalf("expected optional degradation, ready=%v checks=%+v", ok, checks)
	}
}

func TestListenerFailure(t *testing.T) {
	for _, optional := range []bool{false, true} {
		t.Run(fmt.Sprintf("optional=%v", optional), func(t *testing.T) {
			app := appkit.New(appkit.Options{Signals: []os.Signal{}, ReadinessCacheTTL: time.Minute})
			lost := newServer(t, "internal", http.NotFoundHandler())
			public := newServer(t, "public", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			if optional {
				app.RegisterWithPolicy(appkit.Optional, lost)
			} else {
				app.Register(lost)
			}
			app.Register(public)
			cancel, result := runApp(t, app)
			if err := lost.listener.Close(); err != nil {
				t.Fatal(err)
			}
			receive(t, lost.Done())
			if !errors.Is(lost.Err(), net.ErrClosed) || lost.Ready(t.Context()) == nil {
				t.Fatalf("listener exit = %v, ready = %v", lost.Err(), lost.Ready(t.Context()))
			}
			if optional {
				assertDegraded(t, app, lost)
				client := &http.Client{Timeout: 3 * time.Second}
				res, err := client.Get("http://" + public.Addr())
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != http.StatusNoContent {
					t.Fatal(res.Status)
				}
				cancel()
				if err := receive(t, result); err != nil {
					t.Fatal(err)
				}
			} else {
				if app.Ready(t.Context()) == nil {
					t.Fatal("cached success survived a critical exit")
				}
				if err := receive(t, result); !errors.Is(err, net.ErrClosed) {
					t.Fatalf("lost listener cause: %v", err)
				}
			}
			if public.Ready(t.Context()) == nil || !errors.Is(lost.Err(), net.ErrClosed) {
				t.Fatal("cleanup failed or overwrote the first exit")
			}
		})
	}
}

func TestUnexpectedNilExit(t *testing.T) {
	app := appkit.New(appkit.Options{Signals: []os.Signal{}})
	s := newServer(t, "public", http.NotFoundHandler())
	app.Register(s)
	_, result := runApp(t, app)
	// net/http.Serve always returns an error. Publish a nil exit through
	// the same state to verify the component's TerminalResult contract.
	s.state.Go(func() error { return nil })
	if err := receive(t, result); !errors.Is(err, appkit.ErrUnexpectedExit) || s.Err() != nil {
		t.Fatalf("Run = %v, Err = %v", err, s.Err())
	}
}

func TestDrain(t *testing.T) {
	for _, overrun := range []bool{false, true} {
		t.Run(fmt.Sprintf("overrun=%v", overrun), func(t *testing.T) {
			budget := 3 * time.Second
			if overrun {
				budget = 100 * time.Millisecond
			}
			app := appkit.New(appkit.Options{Signals: []os.Signal{}, ShutdownTimeout: budget})
			entered := make(chan struct{})
			release := make(chan struct{})
			aborted := make(chan struct{})
			s := newServer(t, "public", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-release:
					w.WriteHeader(http.StatusNoContent)
				case <-r.Context().Done():
					close(aborted)
				}
			}))
			app.Register(s)
			cancel, result := runApp(t, app)
			response := make(chan error, 1)
			go func() {
				client := &http.Client{Timeout: 6 * time.Second}
				res, err := client.Get("http://" + s.Addr())
				if err == nil {
					res.Body.Close()
					if res.StatusCode != http.StatusNoContent {
						err = errors.New(res.Status)
					}
				}
				response <- err
			}()
			receive(t, entered)
			cancel()
			receive(t, s.Done())
			if s.Ready(t.Context()) == nil || s.Err() != nil || !errors.Is(app.Ready(t.Context()), appkit.ErrShuttingDown) {
				t.Fatal("expected an unready server and app during planned drain")
			}
			if overrun {
				if err := receive(t, result); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "stop public") {
					t.Fatalf("missing deadline or component name: %v", err)
				}
				receive(t, aborted)
				if err := receive(t, response); err == nil {
					t.Fatal("request succeeded after forced close")
				}
				return
			}
			if conn, err := net.DialTimeout("tcp", s.Addr(), time.Second); err == nil {
				conn.Close()
				t.Fatal("accepted a new connection during drain")
			}
			select {
			case err := <-result:
				t.Fatalf("Run returned before active request finished: %v", err)
			case <-aborted:
				t.Fatal("request canceled during graceful drain")
			default:
			}
			close(release)
			if err := receive(t, response); err != nil {
				t.Fatal(err)
			}
			if err := receive(t, result); err != nil {
				t.Fatal(err)
			}
		})
	}
}
