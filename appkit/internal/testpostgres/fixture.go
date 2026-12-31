// Package testpostgres provisions disposable PostgreSQL fixtures for adapter tests.
package testpostgres

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DSN requires an explicit disposable database when storage testing is enabled.
func DSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("APPKIT_TEST_DSN")
	if os.Getenv("APPKIT_STORAGE_INTEGRATION") == "" {
		t.Skip("set APPKIT_STORAGE_INTEGRATION and APPKIT_TEST_DSN for a disposable database")
	}
	if dsn == "" {
		t.Fatal("APPKIT_TEST_DSN is required")
	}
	return dsn
}

// Outbox creates a private schema, optionally seeds the legacy table and
// upgrades it. Neither the relay nor cleanup can touch the default schema.
func Outbox(t *testing.T, seed func(*pgxpool.Pool)) *pgxpool.Pool {
	t.Helper()
	dsn := DSN(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	schema := "outbox_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "5000"
	cfg.MaxConns = 4
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	must(t, err)
	t.Cleanup(db.Close)
	_, err = db.Exec(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := db.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		if err != nil {
			t.Error(err)
		}
	})
	for _, path := range []string{"testdata/legacy.sql", "migrations/001_lease_claims.sql"} {
		sql, err := os.ReadFile("../outbox/" + path)
		must(t, err)
		_, err = db.Exec(ctx, string(sql))
		must(t, err)
		if path == "testdata/legacy.sql" && seed != nil {
			seed(db)
		}
	}
	return db
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
