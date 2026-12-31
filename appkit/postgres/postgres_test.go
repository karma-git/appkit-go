package postgres

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/karma-git/appkit-go/appkit/config"
)

func mapLookup(env map[string]string) config.LookupFunc {
	return func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
}

func writeSyntheticCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "synthetic-pg-ca.example.org"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		t.Fatalf("write CA pem: %v", err)
	}
	return caPath
}

func TestLoadConfigAndReadinessBeforeStart(t *testing.T) {
	env := map[string]string{
		"POSTGRES_DSN":       "postgres://appuser:secret@db.example.org:5432/orders?sslmode=disable",
		"POSTGRES_MAX_CONNS": "12",
	}
	l := config.NewLoaderWithLookup(mapLookup(env))
	cfg := LoadConfig(l)
	if err := l.Err(); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.MaxConns != 12 {
		t.Fatalf("MaxConns = %d, want 12", cfg.MaxConns)
	}
	if cfg.AuthMode != AuthModePassword {
		t.Fatalf("AuthMode = %q, want %q", cfg.AuthMode, AuthModePassword)
	}

	c := NewClient(cfg)
	if err := c.Ready(context.Background()); err == nil {
		t.Fatal("expected Ready to fail before Start")
	}
}

func TestLoadConfigDiscreteFieldsWithSecretFileAndCA(t *testing.T) {
	dir := t.TempDir()
	pwPath := filepath.Join(dir, "password")
	specialPass := rand.Text() + "@:/#?%&+"
	if err := os.WriteFile(pwPath, []byte(specialPass+"\n"), 0o600); err != nil {
		t.Fatalf("write password file: %v", err)
	}
	caPath := writeSyntheticCA(t)

	env := map[string]string{
		"POSTGRES_HOST":          "orders-db.example.org",
		"POSTGRES_PORT":          "5433",
		"POSTGRES_DB":            "orders",
		"POSTGRES_USER":          "orders_app",
		"POSTGRES_PASSWORD_FILE": pwPath,
		"POSTGRES_SSLMODE":       "verify-full",
		"POSTGRES_SSLROOTCERT":   caPath,
		"POSTGRES_MAX_CONNS":     "15",
		"POSTGRES_MIN_CONNS":     "3",
	}
	l := config.NewLoaderWithLookup(mapLookup(env))
	cfg := LoadConfig(l)
	if err := l.Err(); err != nil {
		t.Fatalf("LoadConfig discrete: %v", err)
	}

	poolCfg, err := cfg.BuildPoolConfig(context.Background())
	if err != nil {
		t.Fatalf("BuildPoolConfig: %v", err)
	}
	if poolCfg.ConnConfig.Host != "orders-db.example.org" {
		t.Fatalf("Host = %q, want orders-db.example.org", poolCfg.ConnConfig.Host)
	}
	if poolCfg.ConnConfig.Port != 5433 {
		t.Fatalf("Port = %d, want 5433", poolCfg.ConnConfig.Port)
	}
	if poolCfg.ConnConfig.Database != "orders" {
		t.Fatalf("Database = %q, want orders", poolCfg.ConnConfig.Database)
	}
	if poolCfg.ConnConfig.User != "orders_app" {
		t.Fatalf("User = %q, want orders_app", poolCfg.ConnConfig.User)
	}
	if poolCfg.ConnConfig.Password != specialPass {
		t.Fatal("password from file did not round-trip through the connection URL")
	}
	if poolCfg.ConnConfig.TLSConfig == nil || poolCfg.ConnConfig.TLSConfig.RootCAs == nil {
		t.Fatal("expected TLSConfig with custom RootCAs for verify-full + sslrootcert")
	}
	if poolCfg.ConnConfig.TLSConfig.ServerName != "orders-db.example.org" {
		t.Fatalf("TLS ServerName = %q, want orders-db.example.org", poolCfg.ConnConfig.TLSConfig.ServerName)
	}
	if poolCfg.BeforeConnect != nil {
		t.Fatal("expected nil BeforeConnect in password auth mode")
	}
	if poolCfg.MaxConns != 15 || poolCfg.MinConns != 3 {
		t.Fatalf("pool sizes = (%d,%d), want (15,3)", poolCfg.MaxConns, poolCfg.MinConns)
	}
}

func TestDiscreteIPv6AndDefaultSSLModeWithCA(t *testing.T) {
	caPath := writeSyntheticCA(t)
	cfg := Config{
		Host:        "2001:db8::1",
		Database:    "ledger",
		User:        "ledger_app",
		SSLRootCert: caPath,
	}
	poolCfg, err := cfg.BuildPoolConfig(context.Background())
	if err != nil {
		t.Fatalf("BuildPoolConfig IPv6: %v", err)
	}
	if poolCfg.ConnConfig.Host != "2001:db8::1" || poolCfg.ConnConfig.Port != 5432 {
		t.Fatalf("unexpected host/port: %s:%d", poolCfg.ConnConfig.Host, poolCfg.ConnConfig.Port)
	}
	if poolCfg.ConnConfig.TLSConfig == nil || poolCfg.ConnConfig.TLSConfig.RootCAs == nil {
		t.Fatal("expected verify-full TLSConfig with RootCAs when SSLRootCert is set")
	}
}

func TestMonolithicDSNWithTLSOverrides(t *testing.T) {
	caPath := writeSyntheticCA(t)

	for _, tc := range []struct {
		name string
		dsn  string
	}{
		{
			name: "url dsn",
			dsn:  "postgres://orders_app:secret@orders.c123.us-east-1.rds.amazonaws.com:5432/orders",
		},
		{
			name: "libpq keyword dsn",
			dsn:  "host=orders.c123.us-east-1.rds.amazonaws.com port=5432 dbname=orders user=orders_app password=secret",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{
				DSN:         tc.dsn,
				SSLMode:     "verify-full",
				SSLRootCert: caPath,
			}
			poolCfg, err := cfg.BuildPoolConfig(context.Background())
			if err != nil {
				t.Fatalf("BuildPoolConfig: %v", err)
			}
			if poolCfg.ConnConfig.TLSConfig == nil || poolCfg.ConnConfig.TLSConfig.RootCAs == nil {
				t.Fatal("expected TLSConfig with custom RootCAs")
			}
			if poolCfg.ConnConfig.TLSConfig.ServerName != "orders.c123.us-east-1.rds.amazonaws.com" {
				t.Fatalf("ServerName = %q", poolCfg.ConnConfig.TLSConfig.ServerName)
			}
		})
	}
}

func TestRDSIAMAuthBeforeConnectRefresh(t *testing.T) {
	caPath := writeSyntheticCA(t)
	env := map[string]string{
		"POSTGRES_HOST":        "orders.c123.eu-central-1.rds.amazonaws.com",
		"POSTGRES_PORT":        "5432",
		"POSTGRES_DB":          "orders",
		"POSTGRES_USER":        "orders_iam",
		"POSTGRES_AUTH_MODE":   "iam",
		"POSTGRES_AWS_REGION":  "eu-central-1",
		"POSTGRES_SSLROOTCERT": caPath,
	}
	l := config.NewLoaderWithLookup(mapLookup(env))
	cfg := LoadConfig(l)
	if err := l.Err(); err != nil {
		t.Fatalf("LoadConfig IAM: %v", err)
	}

	var calls atomic.Int32
	cfg.IAMTokenBuilder = func(_ context.Context, endpoint, region, dbUser string) (string, error) {
		if endpoint != "orders.c123.eu-central-1.rds.amazonaws.com:5432" {
			return "", errors.New("unexpected endpoint: " + endpoint)
		}
		if region != "eu-central-1" {
			return "", errors.New("unexpected region: " + region)
		}
		if dbUser != "orders_iam" {
			return "", errors.New("unexpected user: " + dbUser)
		}
		n := calls.Add(1)
		if n == 1 {
			return "synthetic-iam-token-1", nil
		}
		return "synthetic-iam-token-2", nil
	}

	poolCfg, err := cfg.BuildPoolConfig(context.Background())
	if err != nil {
		t.Fatalf("BuildPoolConfig IAM: %v", err)
	}
	if poolCfg.BeforeConnect == nil {
		t.Fatal("expected BeforeConnect hook for IAM auth")
	}
	if poolCfg.ConnConfig.TLSConfig == nil || poolCfg.ConnConfig.TLSConfig.RootCAs == nil {
		t.Fatal("expected TLSConfig with RootCAs for IAM + SSLRootCert")
	}

	connCfg := poolCfg.ConnConfig.Copy()
	if err := poolCfg.BeforeConnect(context.Background(), connCfg); err != nil {
		t.Fatalf("first BeforeConnect: %v", err)
	}
	if connCfg.Password != "synthetic-iam-token-1" {
		t.Fatalf("first token = %q, want synthetic-iam-token-1", connCfg.Password)
	}

	if err := poolCfg.BeforeConnect(context.Background(), connCfg); err != nil {
		t.Fatalf("second BeforeConnect: %v", err)
	}
	if connCfg.Password != "synthetic-iam-token-2" {
		t.Fatalf("second token = %q, want synthetic-iam-token-2", connCfg.Password)
	}
}

func TestRDSIAMAuthRegionFallbackAndTokenError(t *testing.T) {
	env := map[string]string{
		"POSTGRES_HOST":      "orders.c123.us-west-2.rds.amazonaws.com",
		"POSTGRES_DB":        "orders",
		"POSTGRES_USER":      "orders_iam",
		"POSTGRES_AUTH_MODE": "iam",
		"AWS_REGION":         "us-west-2",
	}
	l := config.NewLoaderWithLookup(mapLookup(env))
	cfg := LoadConfig(l)
	if err := l.Err(); err != nil {
		t.Fatalf("LoadConfig IAM fallback region: %v", err)
	}
	if cfg.AWSRegion != "us-west-2" {
		t.Fatalf("AWSRegion = %q, want us-west-2", cfg.AWSRegion)
	}

	cfg.IAMTokenBuilder = func(context.Context, string, string, string) (string, error) {
		return "", errors.New("sts unavailable")
	}
	poolCfg, err := cfg.BuildPoolConfig(context.Background())
	if err != nil {
		t.Fatalf("BuildPoolConfig: %v", err)
	}
	if poolCfg.ConnConfig.TLSConfig == nil {
		t.Fatal("expected TLS to be enabled by default in IAM mode")
	}
	if err := poolCfg.BeforeConnect(context.Background(), poolCfg.ConnConfig.Copy()); err == nil || !strings.Contains(err.Error(), "sts unavailable") {
		t.Fatalf("expected token builder error, got %v", err)
	}
}

func TestMigratorBackwardsCompatAndWithConfig(t *testing.T) {
	fsys := fstest.MapFS{
		"00001_init.sql": &fstest.MapFile{
			Data: []byte("-- +goose Up\nSELECT 1;\n"),
		},
	}

	// Legacy constructor fails cleanly on empty DSN.
	legacyEmpty := NewMigrator("", fsys)
	if _, _, err := legacyEmpty.openProvider(context.Background()); err == nil {
		t.Fatal("expected error for empty legacy DSN")
	}

	// Legacy constructor works with DSN.
	legacy := NewMigrator("postgres://u:p@db.example.org:5432/orders?sslmode=disable", fsys)
	prov, closeDB, err := legacy.openProvider(context.Background())
	if err != nil {
		t.Fatalf("legacy openProvider: %v", err)
	}
	if prov == nil {
		t.Fatal("expected non-nil goose provider")
	}
	_ = closeDB()

	// NewMigratorWithConfig shares discrete fields, custom CA, and IAM BeforeConnect.
	caPath := writeSyntheticCA(t)
	cfg := Config{
		Host:        "orders.c123.us-east-1.rds.amazonaws.com",
		Port:        5432,
		Database:    "orders",
		User:        "orders_migrator",
		AuthMode:    AuthModeIAM,
		AWSRegion:   "us-east-1",
		SSLRootCert: caPath,
		IAMTokenBuilder: func(context.Context, string, string, string) (string, error) {
			return "migrator-iam-token", nil
		},
	}
	mig := NewMigratorWithConfig(cfg, fsys)
	if mig.Name() != "postgres" {
		t.Fatalf("Name() = %q, want postgres", mig.Name())
	}
	prov2, closeDB2, err := mig.openProvider(context.Background())
	if err != nil {
		t.Fatalf("NewMigratorWithConfig openProvider: %v", err)
	}
	if prov2 == nil {
		t.Fatal("expected non-nil goose provider")
	}
	_ = closeDB2()
}

func TestLoadConfigValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "missing dsn and host",
			env:  map[string]string{},
			want: "POSTGRES_DSN",
		},
		{
			name: "discrete missing db and user",
			env: map[string]string{
				"POSTGRES_HOST": "db.example.org",
			},
			want: "POSTGRES_DB",
		},
		{
			name: "invalid auth mode",
			env: map[string]string{
				"POSTGRES_DSN":       "postgres://u:p@db.example.org:5432/orders",
				"POSTGRES_AUTH_MODE": "kerberos",
			},
			want: "POSTGRES_AUTH_MODE",
		},
		{
			name: "iam without region",
			env: map[string]string{
				"POSTGRES_HOST":      "orders.rds.example.org",
				"POSTGRES_DB":        "orders",
				"POSTGRES_USER":      "orders_iam",
				"POSTGRES_AUTH_MODE": "iam",
			},
			want: "POSTGRES_AWS_REGION",
		},
		{
			name: "invalid sslmode",
			env: map[string]string{
				"POSTGRES_DSN":     "postgres://u:p@db.example.org:5432/orders",
				"POSTGRES_SSLMODE": "strict",
			},
			want: "POSTGRES_SSLMODE",
		},
		{
			name: "invalid port",
			env: map[string]string{
				"POSTGRES_HOST": "db.example.org",
				"POSTGRES_PORT": "70000",
				"POSTGRES_DB":   "orders",
				"POSTGRES_USER": "app",
			},
			want: "POSTGRES_PORT",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := config.NewLoaderWithLookup(mapLookup(tc.env))
			_ = LoadConfig(l)
			err := l.Err()
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

func TestBuildPoolConfigInvalidCAFile(t *testing.T) {
	cfg := Config{
		Host:        "db.example.org",
		Database:    "orders",
		User:        "app",
		SSLMode:     "verify-full",
		SSLRootCert: filepath.Join(t.TempDir(), "does-not-exist.pem"),
	}
	if _, err := cfg.BuildPoolConfig(context.Background()); err == nil {
		t.Fatal("expected error for missing SSLRootCert file")
	}
}

func TestInvalidDSNDoesNotExposeCredentials(t *testing.T) {
	disposable := rand.Text()
	for _, dsn := range []string{
		"postgres://app:" + disposable + "%ZZ@db.example.org/orders",
		"host=db.example.org user=app port=" + disposable,
	} {
		cfg := Config{DSN: dsn}
		_, err := cfg.BuildPoolConfig(context.Background())
		if err == nil || strings.Contains(err.Error(), disposable) {
			t.Fatal("expected a connection configuration error with no DSN contents")
		}
	}
}

func TestIAMRejectsPlaintextAndAlternateEndpoints(t *testing.T) {
	for _, tc := range []struct {
		name string
		dsn  string
		want string
	}{
		{"plaintext URL", "postgres://app@db.example.org/orders?sslmode=disable", "requires TLS"},
		{"plaintext fallback", "host=db.example.org user=app dbname=orders sslmode=prefer", "requires TLS"},
		{"alternate endpoint", "postgres://app@db.example.org,other.example.org/orders?sslmode=require", "single endpoint"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{DSN: tc.dsn, AuthMode: AuthModeIAM, AWSRegion: "us-east-1"}
			_, err := cfg.BuildPoolConfig(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}
