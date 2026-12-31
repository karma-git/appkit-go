package orders

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/karma-git/appkit-go/appkit"
	"github.com/karma-git/appkit-go/appkit/config"
	"github.com/karma-git/appkit-go/appkit/kafka"
	"github.com/karma-git/appkit-go/appkit/mcp"
	"github.com/karma-git/appkit-go/appkit/postgres"
	"github.com/karma-git/appkit-go/appkit/redis"
	"github.com/karma-git/appkit-go/appkit/rpc"
	"github.com/karma-git/appkit-go/appkit/s3"
)

func TestAdapterSecrets(t *testing.T) {
	file := filepath.Join(t.TempDir(), "private-path")
	keys := []string{"POSTGRES_PASSWORD", "REDIS_PASSWORD", "KAFKA_SASL_PASSWORD", "S3_SECRET_ACCESS_KEY"}
	env := map[string]string{
		"POSTGRES_HOST": "db", "POSTGRES_DB": "orders", "POSTGRES_USER": "writer",
		"REDIS_ADDR": "cache:6379", "S3_BUCKET": "files", "S3_ACCESS_KEY_ID": "id",
		"KAFKA_BROKERS": "broker:9092", "KAFKA_AUTH_MODE": "scram-sha-256", "KAFKA_SASL_USERNAME": "writer",
	}
	for _, key := range keys {
		env[key], env[key+"_FILE"] = "inline-value", file
	}
	for _, available := range []bool{false, true} {
		want := ""
		if available {
			want = "from-file"
			must(t, os.WriteFile(file, []byte(want+"\r\n"), 0600))
		}
		l := config.NewLoaderWithLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
		if postgres.LoadConfig(l).Password != want || redis.LoadConfig(l).Password != want ||
			kafka.LoadConfig(l, "orders").SASLPassword != want || s3.LoadConfig(l).SecretAccessKey != want {
			t.Fatal("adapter ignored the selected file")
		}
		if available {
			must(t, l.Err())
			continue
		}
		err := l.Err()
		if err == nil || strings.Contains(err.Error(), "private-path") || strings.Contains(err.Error(), "inline-value") {
			t.Fatal("missing or unsafe diagnostics")
		}
		for _, key := range keys {
			if !strings.Contains(err.Error(), key+"_FILE") {
				t.Errorf("missing failure for %s", key)
			}
		}
	}
}

// MCP is a consumer opt-in. The RPC listener must never serve its routes.
func TestMCPOptIn(t *testing.T) {
	for _, enabled := range []string{"", "true"} {
		l := config.NewLoaderWithLookup(func(k string) (string, bool) {
			return enabled, k == "MCP_ENABLED" && enabled != ""
		})
		base := config.LoadBase(l, "orders")
		must(t, l.Err())
		app := newApp(base, nil, io.Discard)
		api, err := rpc.NewServer(rpc.ServerConfig{HTTPAddr: "127.0.0.1:0"})
		must(t, err)
		app.Register(api)
		tools, err := mcp.NewServer(mcp.ServerConfig{Addr: "127.0.0.1:0"})
		must(t, err)
		if base.MCPEnabled {
			app.RegisterWithPolicy(appkit.Optional, tools)
		}
		stop, wait := serve(t, app)
		if (tools.Ready(t.Context()) == nil) != (enabled == "true") {
			t.Fatal("unexpected MCP listener state")
		}
		check := func(addr string, want int) {
			t.Helper()
			res, err := http.Post("http://"+addr+"/mcp", "application/json", strings.NewReader("{}"))
			must(t, err)
			res.Body.Close()
			if res.StatusCode != want {
				t.Fatalf("POST /mcp = %d, want %d", res.StatusCode, want)
			}
		}
		check(api.Addr(), http.StatusNotFound)
		if base.MCPEnabled {
			check(tools.Addr(), http.StatusForbidden)
			must(t, tools.Stop(t.Context()))
			check(api.Addr(), http.StatusNotFound)
		}
		stop()
		must(t, wait())
		if tools.Ready(t.Context()) == nil {
			t.Fatal("MCP still ready after shutdown")
		}
	}
}
