// Package postgres manages PostgreSQL connection pools and Goose migrations.
package postgres

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/rds/auth"
	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/karma-git/appkit-go/appkit/config"
	"github.com/karma-git/appkit-go/appkit/internal/background"
	"github.com/pressly/goose/v3"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// AuthMode selects how PostgreSQL connections authenticate.
type AuthMode string

const (
	// AuthModePassword uses static password authentication (default).
	AuthModePassword AuthMode = "password"
	// AuthModeIAM uses short-lived AWS RDS IAM authentication tokens via BeforeConnect.
	AuthModeIAM AuthMode = "iam"
)

// IAMTokenFunc generates an AWS RDS IAM authentication token for endpoint (<host>:<port>),
// AWS region, and database user.
type IAMTokenFunc func(ctx context.Context, endpoint, region, dbUser string) (string, error)

// Config configures the PostgreSQL pgxpool client and migrator.
// Connections can be configured either via a monolithic DSN (POSTGRES_DSN / POSTGRES_DSN_FILE)
// or via discrete connection fields (POSTGRES_HOST, POSTGRES_PORT, POSTGRES_DB, POSTGRES_USER,
// POSTGRES_PASSWORD / POSTGRES_PASSWORD_FILE, POSTGRES_SSLMODE, POSTGRES_SSLROOTCERT).
type Config struct {
	DSN               string
	Host              string
	Port              int
	Database          string
	User              string
	Password          string
	SSLMode           string
	SSLRootCert       string
	AuthMode          AuthMode
	AWSRegion         string
	MaxConns          int32
	MinConns          int32
	MaxConnLifetime   time.Duration
	HealthCheckPeriod time.Duration
	TracerProvider    trace.TracerProvider
	MeterProvider     metric.MeterProvider

	// IAMTokenBuilder overrides AWS RDS IAM token generation (primarily for unit tests).
	IAMTokenBuilder IAMTokenFunc
}

var validSSLModes = map[string]struct{}{
	"":            {},
	"disable":     {},
	"allow":       {},
	"prefer":      {},
	"require":     {},
	"verify-ca":   {},
	"verify-full": {},
}

// LoadConfig reads PostgreSQL configuration from environment variables.
// Either POSTGRES_DSN / POSTGRES_DSN_FILE or discrete POSTGRES_HOST + POSTGRES_DB + POSTGRES_USER
// must be provided.
func LoadConfig(l *config.Loader) Config {
	dsn := l.Secret("POSTGRES_DSN", "")
	host := l.String("POSTGRES_HOST", "")
	port := l.Int("POSTGRES_PORT", 5432)
	database := l.String("POSTGRES_DB", "")
	user := l.String("POSTGRES_USER", "")
	sslMode := strings.ToLower(l.String("POSTGRES_SSLMODE", ""))
	sslRootCert := l.String("POSTGRES_SSLROOTCERT", "")
	authMode := AuthMode(strings.ToLower(l.String("POSTGRES_AUTH_MODE", string(AuthModePassword))))
	awsRegion := l.String("POSTGRES_AWS_REGION", l.String("AWS_REGION", ""))
	var password string
	if dsn == "" && authMode == AuthModePassword {
		password = l.Secret("POSTGRES_PASSWORD", "")
	}

	if authMode != AuthModePassword && authMode != AuthModeIAM {
		l.Errorf("POSTGRES_AUTH_MODE: must be %q or %q, got %q", AuthModePassword, AuthModeIAM, authMode)
	}
	if _, ok := validSSLModes[sslMode]; !ok {
		l.Errorf("POSTGRES_SSLMODE: invalid sslmode %q", sslMode)
	}
	if port <= 0 || port > 65535 {
		l.Errorf("POSTGRES_PORT: must be between 1 and 65535, got %d", port)
	}

	if dsn == "" {
		if host == "" {
			l.Errorf("POSTGRES_DSN (or POSTGRES_DSN_FILE) or POSTGRES_HOST is required")
		} else {
			if database == "" {
				l.Errorf("POSTGRES_DB is required when POSTGRES_HOST is set")
			}
			if user == "" {
				l.Errorf("POSTGRES_USER is required when POSTGRES_HOST is set")
			}
		}
	}

	if authMode == AuthModeIAM && awsRegion == "" {
		l.Errorf("POSTGRES_AWS_REGION (or AWS_REGION) is required when POSTGRES_AUTH_MODE=%s", AuthModeIAM)
	}

	return Config{
		DSN:               dsn,
		Host:              host,
		Port:              port,
		Database:          database,
		User:              user,
		Password:          password,
		SSLMode:           sslMode,
		SSLRootCert:       sslRootCert,
		AuthMode:          authMode,
		AWSRegion:         awsRegion,
		MaxConns:          int32(l.Int("POSTGRES_MAX_CONNS", 20)),
		MinConns:          int32(l.Int("POSTGRES_MIN_CONNS", 2)),
		MaxConnLifetime:   l.Duration("POSTGRES_MAX_CONN_LIFETIME", 30*time.Minute),
		HealthCheckPeriod: l.Duration("POSTGRES_HEALTH_CHECK_PERIOD", 30*time.Second),
	}
}

// normalizedAuthMode returns AuthModePassword when empty.
func (c Config) normalizedAuthMode() AuthMode {
	mode := AuthMode(strings.ToLower(strings.TrimSpace(string(c.AuthMode))))
	if mode == "" {
		return AuthModePassword
	}
	return mode
}

// effectiveDSN builds the connection string from either monolithic DSN (with optional TLS overrides)
// or discrete connection fields.
func (c Config) effectiveDSN() (string, error) {
	authMode := c.normalizedAuthMode()
	if authMode != AuthModePassword && authMode != AuthModeIAM {
		return "", fmt.Errorf("postgres: unsupported auth mode %q", c.AuthMode)
	}
	sslMode := strings.ToLower(strings.TrimSpace(c.SSLMode))
	if _, ok := validSSLModes[sslMode]; !ok {
		return "", fmt.Errorf("postgres: invalid sslmode %q", c.SSLMode)
	}

	if strings.TrimSpace(c.DSN) != "" {
		return applyDSNOverrides(strings.TrimSpace(c.DSN), sslMode, strings.TrimSpace(c.SSLRootCert), authMode)
	}

	host := strings.TrimSpace(c.Host)
	if host == "" {
		return "", fmt.Errorf("postgres: DSN or Host is required")
	}
	if strings.TrimSpace(c.Database) == "" {
		return "", fmt.Errorf("postgres: Database is required when Host is set")
	}
	if strings.TrimSpace(c.User) == "" {
		return "", fmt.Errorf("postgres: User is required when Host is set")
	}

	port := c.Port
	if port == 0 {
		port = 5432
	}
	if port < 1 || port > 65535 {
		return "", fmt.Errorf("postgres: invalid port %d", port)
	}

	if sslMode == "" {
		if strings.TrimSpace(c.SSLRootCert) != "" {
			sslMode = "verify-full"
		} else if authMode == AuthModeIAM {
			sslMode = "require"
		}
	}

	u := &url.URL{
		Scheme: "postgres",
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
		Path:   "/" + c.Database,
	}
	if authMode != AuthModeIAM && c.Password != "" {
		u.User = url.UserPassword(c.User, c.Password)
	} else {
		u.User = url.User(c.User)
	}

	q := url.Values{}
	if sslMode != "" {
		q.Set("sslmode", sslMode)
	}
	if rootCert := strings.TrimSpace(c.SSLRootCert); rootCert != "" {
		q.Set("sslrootcert", rootCert)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func applyDSNOverrides(dsn, sslMode, sslRootCert string, authMode AuthMode) (string, error) {
	isURL := strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://")
	if isURL {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", fmt.Errorf("postgres: invalid DSN URL")
		}
		q := u.Query()
		if sslMode != "" {
			q.Set("sslmode", sslMode)
		} else if q.Get("sslmode") == "" {
			if sslRootCert != "" {
				q.Set("sslmode", "verify-full")
			} else if authMode == AuthModeIAM {
				q.Set("sslmode", "require")
			}
		}
		if sslRootCert != "" {
			q.Set("sslrootcert", sslRootCert)
		}
		u.RawQuery = q.Encode()
		return u.String(), nil
	}

	// Libpq keyword=value DSN.
	hasSSLMode := strings.Contains(dsn, "sslmode=")
	var extra []string
	if sslMode != "" {
		extra = append(extra, "sslmode="+quoteLibpqValue(sslMode))
	} else if !hasSSLMode {
		if sslRootCert != "" {
			extra = append(extra, "sslmode='verify-full'")
		} else if authMode == AuthModeIAM {
			extra = append(extra, "sslmode='require'")
		}
	}
	if sslRootCert != "" {
		extra = append(extra, "sslrootcert="+quoteLibpqValue(sslRootCert))
	}
	if len(extra) == 0 {
		return dsn, nil
	}
	return dsn + " " + strings.Join(extra, " "), nil
}

func quoteLibpqValue(v string) string {
	escaped := strings.ReplaceAll(v, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `'`, `\'`)
	return "'" + escaped + "'"
}

// BuildPoolConfig builds a *pgxpool.Config with TLS, pool sizing, OTel tracing,
// and optional AWS RDS IAM BeforeConnect authentication. Shared by Client and Migrator.
func (c Config) BuildPoolConfig(ctx context.Context) (*pgxpool.Config, error) {
	dsn, err := c.effectiveDSN()
	if err != nil {
		return nil, err
	}

	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		// Parser errors can contain the raw DSN, including secrets.
		return nil, fmt.Errorf("postgres: invalid connection configuration; check DSN and TLS settings")
	}

	if c.MaxConns > 0 {
		poolCfg.MaxConns = c.MaxConns
	}
	if c.MinConns > 0 {
		poolCfg.MinConns = c.MinConns
	}
	if c.MaxConnLifetime > 0 {
		poolCfg.MaxConnLifetime = c.MaxConnLifetime
	}
	if c.HealthCheckPeriod > 0 {
		poolCfg.HealthCheckPeriod = c.HealthCheckPeriod
	}

	tracerOpts := []otelpgx.Option{}
	if c.TracerProvider != nil {
		tracerOpts = append(tracerOpts, otelpgx.WithTracerProvider(c.TracerProvider))
	}
	if c.MeterProvider != nil {
		tracerOpts = append(tracerOpts, otelpgx.WithMeterProvider(c.MeterProvider))
	}
	poolCfg.ConnConfig.Tracer = otelpgx.NewTracer(tracerOpts...)

	if c.normalizedAuthMode() == AuthModeIAM {
		region := strings.TrimSpace(c.AWSRegion)
		if region == "" {
			return nil, fmt.Errorf("postgres: AWSRegion is required for IAM auth mode")
		}
		if poolCfg.ConnConfig.Host == "" {
			return nil, fmt.Errorf("postgres: host is required for IAM auth mode")
		}
		if poolCfg.ConnConfig.User == "" {
			return nil, fmt.Errorf("postgres: user is required for IAM auth mode")
		}
		if poolCfg.ConnConfig.TLSConfig == nil {
			return nil, fmt.Errorf("postgres: IAM auth requires TLS")
		}
		for _, fallback := range poolCfg.ConnConfig.Fallbacks {
			if fallback.TLSConfig == nil {
				return nil, fmt.Errorf("postgres: IAM auth requires TLS for all connections")
			}
			if fallback.Host != poolCfg.ConnConfig.Host || fallback.Port != poolCfg.ConnConfig.Port {
				return nil, fmt.Errorf("postgres: IAM auth requires a single endpoint")
			}
		}

		tokenFn := c.IAMTokenBuilder
		if tokenFn == nil {
			awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
			if err != nil {
				return nil, fmt.Errorf("postgres: load AWS config for IAM auth: %w", err)
			}
			creds := awsCfg.Credentials
			tokenFn = func(tokenCtx context.Context, endpoint, awsRegion, dbUser string) (string, error) {
				return auth.BuildAuthToken(tokenCtx, endpoint, awsRegion, dbUser, creds)
			}
		}

		poolCfg.BeforeConnect = func(connectCtx context.Context, cc *pgx.ConnConfig) error {
			port := cc.Port
			if port == 0 {
				port = 5432
			}
			endpoint := net.JoinHostPort(cc.Host, strconv.Itoa(int(port)))
			token, err := tokenFn(connectCtx, endpoint, region, cc.User)
			if err != nil {
				return fmt.Errorf("postgres: build RDS IAM auth token: %w", err)
			}
			cc.Password = token
			return nil
		}
	}

	return poolCfg, nil
}

// Client manages a pgxpool.Pool and implements appkit.Component and appkit.ReadinessChecker.
type Client struct {
	cfg  Config
	mu   sync.RWMutex
	pool *pgxpool.Pool
}

// NewClient constructs a PostgreSQL Client. Call Start to establish the pool.
func NewClient(cfg Config) *Client {
	return &Client{cfg: cfg}
}

func (c *Client) Name() string { return "postgres" }

// Pool returns the underlying pgxpool.Pool (nil before Start).
func (c *Client) Pool() *pgxpool.Pool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.pool
}

func (c *Client) Start(ctx context.Context) error {
	poolCfg, err := c.cfg.BuildPoolConfig(ctx)
	if err != nil {
		return err
	}

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return fmt.Errorf("postgres: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return fmt.Errorf("postgres: ping: %w", err)
	}
	c.mu.Lock()
	c.pool = pool
	c.mu.Unlock()
	return nil
}

func (c *Client) Stop(ctx context.Context) error {
	c.mu.Lock()
	pool := c.pool
	c.pool = nil
	c.mu.Unlock()
	if pool != nil {
		return background.Close(ctx, func() error {
			pool.Close()
			return nil
		})
	}
	return nil
}

func (c *Client) Ready(ctx context.Context) error {
	pool := c.Pool()
	if pool == nil {
		return fmt.Errorf("postgres pool not started")
	}
	return pool.Ping(ctx)
}

// Migrator runs goose SQL migrations from an fs.FS (typically embed.FS) and implements appkit.Migrator.
type Migrator struct {
	cfg  Config
	fsys fs.FS
}

// NewMigrator builds a goose-backed PostgreSQL migrator from a DSN string.
// For discrete fields, custom CA bundles, or AWS RDS IAM authentication, prefer NewMigratorWithConfig.
func NewMigrator(dsn string, fsys fs.FS) *Migrator {
	return NewMigratorWithConfig(Config{DSN: dsn}, fsys)
}

// NewMigratorWithConfig builds a goose-backed PostgreSQL migrator sharing the exact same
// Config, TLS, and authentication pipeline as Client.
func NewMigratorWithConfig(cfg Config, fsys fs.FS) *Migrator {
	return &Migrator{cfg: cfg, fsys: fsys}
}

func (m *Migrator) Name() string { return "postgres" }

func (m *Migrator) openProvider(ctx context.Context) (*goose.Provider, func() error, error) {
	poolCfg, err := m.cfg.BuildPoolConfig(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("postgres migrator: %w", err)
	}
	var opts []stdlib.OptionOpenDB
	if poolCfg.BeforeConnect != nil {
		opts = append(opts, stdlib.OptionBeforeConnect(poolCfg.BeforeConnect))
	}
	db := stdlib.OpenDB(*poolCfg.ConnConfig, opts...)
	provider, err := goose.NewProvider(goose.DialectPostgres, db, m.fsys)
	if err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("postgres migrator: init goose: %w", err)
	}
	return provider, db.Close, nil
}

func (m *Migrator) Up(ctx context.Context) error {
	provider, closeDB, err := m.openProvider(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = closeDB() }()

	_, err = provider.Up(ctx)
	return err
}

func (m *Migrator) Status(ctx context.Context) (string, error) {
	provider, closeDB, err := m.openProvider(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = closeDB() }()

	statuses, err := provider.Status(ctx)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, s := range statuses {
		fmt.Fprintf(&b, "%-10s %d %s\n", s.State, s.Source.Version, s.Source.Path)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}
