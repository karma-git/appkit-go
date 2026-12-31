package background_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/karma-git/appkit-go/appkit"
	"github.com/karma-git/appkit-go/appkit/internal/background"
	"github.com/karma-git/appkit-go/appkit/mcp"
	"github.com/karma-git/appkit-go/appkit/obs"
	"github.com/karma-git/appkit-go/appkit/rpc"
)

func TestCloseDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err := background.Close(ctx, func() error { <-release; return nil })
		close(release)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}

type httpComponent interface {
	appkit.Component
	appkit.ReadinessChecker
	Addr() string
}

func TestHTTPStopDeadline(t *testing.T) {
	for _, name := range []string{"rpc", "mcp", "admin"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			entered := make(chan struct{})
			exited := make(chan struct{})
			block := func(request context.Context) {
				close(entered)
				select {
				case <-request.Done():
					close(exited)
				case <-ctx.Done():
				}
			}
			handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { block(r.Context()) })
			const addr = "127.0.0.1:0"
			var srv httpComponent
			var path string
			switch name {
			case "rpc":
				s, err := rpc.NewServer(rpc.ServerConfig{HTTPAddr: addr, GRPCAddr: addr})
				if err != nil {
					t.Fatal(err)
				}
				s.MountPublicHTTP("/hold", handler)
				srv, path = s, "/hold"
			case "mcp":
				s, err := mcp.NewServer(mcp.ServerConfig{Addr: addr,
					AuthScopes:         func(context.Context, string, []string) error { return nil },
					HTTPAuthMiddleware: func(http.Handler) http.Handler { return handler },
				})
				if err != nil {
					t.Fatal(err)
				}
				srv, path = s, "/mcp"
			case "admin":
				srv = obs.NewAdminServer(obs.AdminConfig{Addr: addr, Readiness: func(ctx context.Context) (bool, []appkit.ReadinessResult) {
					block(ctx)
					return false, nil
				}})
				path = "/readyz"
			}
			if err := srv.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = srv.Stop(ctx) }()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+srv.Addr()+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				if res, err := http.DefaultClient.Do(req); err == nil {
					res.Body.Close()
				}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("request did not reach listener")
			}
			expired, stop := context.WithTimeout(ctx, 0)
			defer stop()
			if err := srv.Stop(expired); !errors.Is(err, context.DeadlineExceeded) || srv.Ready(ctx) == nil {
				t.Fatalf("stop=%v", err)
			}
			select {
			case <-exited:
			case <-ctx.Done():
				t.Fatal("active request not canceled on overrun")
			}
		})
	}
}
