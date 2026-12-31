package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/karma-git/appkit-go/appkit/internal/testpostgres"
)

// Rotate only a freshly generated role on the disposable server. The
// configured administrator and credentials are never modified.
func TestPasswordRotation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, testpostgres.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	role := "appkit_" + strings.ToLower(rand.Text())
	password := rand.Text()
	if _, err := admin.Exec(ctx, "CREATE ROLE "+role+" LOGIN PASSWORD '"+password+"'"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	}()
	server := admin.Config()
	cfg := Config{Host: server.Host, Port: int(server.Port), Database: server.Database,
		User: role, Password: password, MaxConns: 1}
	client := NewClient(cfg)
	if err := client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer client.Stop(ctx)
	cfg.Password = rand.Text()
	if _, err := admin.Exec(ctx, "ALTER ROLE "+role+" PASSWORD '"+cfg.Password+"'"); err != nil {
		t.Fatal(err)
	}
	client.Pool().Reset()
	var auth *pgconn.PgError
	if err := client.Ready(ctx); !errors.As(err, &auth) || auth.Code != "28P01" || strings.Contains(err.Error(), password) {
		t.Fatal("expected a safe reconnect failure with stale credentials")
	}
	if err := client.Stop(ctx); err != nil || client.Pool() != nil {
		t.Fatal("old pool did not shut down")
	}
	replacement := NewClient(cfg)
	if err := replacement.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer replacement.Stop(ctx)
	replacement.Pool().Reset()
	if err := replacement.Ready(ctx); err != nil {
		t.Fatalf("reconnect with new credentials: %v", err)
	}
}
