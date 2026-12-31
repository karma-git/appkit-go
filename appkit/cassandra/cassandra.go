// Package cassandra provides an Experimental Cassandra client and CQL migrator.
package cassandra

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	gocql "github.com/apache/cassandra-gocql-driver/v2"
	"github.com/karma-git/appkit-go/appkit/config"
	"github.com/karma-git/appkit-go/appkit/internal/background"
)

// Config configures the Apache Cassandra / ScyllaDB session and migrator.
type Config struct {
	Hosts       []string
	Keyspace    string
	Username    string
	Password    string
	Consistency gocql.Consistency
	Timeout     time.Duration
	ConnectWait time.Duration
}

// LoadConfig loads Cassandra configuration from environment variables
// (CASSANDRA_HOSTS, CASSANDRA_KEYSPACE, CASSANDRA_USERNAME, CASSANDRA_PASSWORD/_FILE).
func LoadConfig(l *config.Loader) Config {
	hosts := l.CSV("CASSANDRA_HOSTS", nil)
	if len(hosts) == 0 {
		_ = l.RequiredString("CASSANDRA_HOSTS")
	}
	consistency := gocql.LocalQuorum
	switch strings.ToLower(l.String("CASSANDRA_CONSISTENCY", "local_quorum")) {
	case "one":
		consistency = gocql.One
	case "quorum":
		consistency = gocql.Quorum
	case "local_one":
		consistency = gocql.LocalOne
	case "local_quorum":
		consistency = gocql.LocalQuorum
	}
	return Config{
		Hosts:       hosts,
		Keyspace:    l.RequiredString("CASSANDRA_KEYSPACE"),
		Username:    l.String("CASSANDRA_USERNAME", ""),
		Password:    l.Secret("CASSANDRA_PASSWORD", ""),
		Consistency: consistency,
		Timeout:     l.Duration("CASSANDRA_TIMEOUT", 5*time.Second),
		ConnectWait: l.Duration("CASSANDRA_CONNECT_TIMEOUT", 10*time.Second),
	}
}

func (c Config) clusterConfig() *gocql.ClusterConfig {
	cluster := gocql.NewCluster(c.Hosts...)
	cluster.Keyspace = c.Keyspace
	cluster.Consistency = c.Consistency
	if cluster.Consistency == 0 {
		cluster.Consistency = gocql.LocalQuorum
	}
	if c.Timeout > 0 {
		cluster.Timeout = c.Timeout
	}
	if c.ConnectWait > 0 {
		cluster.ConnectTimeout = c.ConnectWait
	}
	if c.Username != "" || c.Password != "" {
		cluster.Authenticator = gocql.PasswordAuthenticator{
			Username: c.Username,
			Password: c.Password,
		}
	}
	return cluster
}

// Client manages a *gocql.Session and implements appkit.Component and appkit.ReadinessChecker.
type Client struct {
	cfg     Config
	mu      sync.RWMutex
	session *gocql.Session
}

// NewClient constructs a Cassandra Client. Call Start to open the cluster session.
func NewClient(cfg Config) *Client {
	return &Client{cfg: cfg}
}

func (c *Client) Name() string { return "cassandra" }

// Session returns the underlying *gocql.Session (nil before Start).
func (c *Client) Session() *gocql.Session {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.session
}

func (c *Client) Start(_ context.Context) error {
	if len(c.cfg.Hosts) == 0 {
		return fmt.Errorf("cassandra: Hosts is empty")
	}
	sess, err := c.cfg.clusterConfig().CreateSession()
	if err != nil {
		return fmt.Errorf("cassandra: create session: %w", err)
	}
	c.mu.Lock()
	c.session = sess
	c.mu.Unlock()
	return nil
}

func (c *Client) Stop(ctx context.Context) error {
	c.mu.Lock()
	sess := c.session
	c.session = nil
	c.mu.Unlock()
	if sess != nil {
		return background.Close(ctx, func() error {
			sess.Close()
			return nil
		})
	}
	return nil
}

func (c *Client) Ready(ctx context.Context) error {
	sess := c.Session()
	if sess == nil {
		return fmt.Errorf("cassandra session not started")
	}
	return sess.Query("SELECT now() FROM system.local").ExecContext(ctx)
}

// Migrator applies lexicographically-ordered *.cql migration files from an fs.FS
// and records applied checksums in the keyspace's schema_migrations table.
type Migrator struct {
	cfg  Config
	fsys fs.FS
}

// NewMigrator builds a CQL migrator implementing appkit.Migrator.
func NewMigrator(cfg Config, fsys fs.FS) *Migrator {
	return &Migrator{cfg: cfg, fsys: fsys}
}

func (m *Migrator) Name() string { return "cassandra" }

const createMigrationsTableCQL = `CREATE TABLE IF NOT EXISTS schema_migrations (
	name text PRIMARY KEY,
	checksum text,
	applied_at timestamp
)`

func (m *Migrator) Up(ctx context.Context) error {
	sess, err := m.cfg.clusterConfig().CreateSession()
	if err != nil {
		return fmt.Errorf("cassandra migrator: connect: %w", err)
	}
	defer sess.Close()

	if err := sess.Query(createMigrationsTableCQL).ExecContext(ctx); err != nil {
		return fmt.Errorf("cassandra migrator: ensure schema_migrations: %w", err)
	}

	applied, err := loadAppliedMigrations(ctx, sess)
	if err != nil {
		return err
	}

	files, err := listCQLFiles(m.fsys)
	if err != nil {
		return err
	}

	for _, name := range files {
		raw, err := fs.ReadFile(m.fsys, name)
		if err != nil {
			return fmt.Errorf("cassandra migrator: read %s: %w", name, err)
		}
		sum := sha256Hex(raw)
		if prevSum, ok := applied[name]; ok {
			if prevSum != sum {
				return fmt.Errorf("cassandra migrator: checksum mismatch for already-applied migration %s", name)
			}
			continue
		}
		for _, stmt := range splitCQLStatements(string(raw)) {
			if err := sess.Query(stmt).ExecContext(ctx); err != nil {
				return fmt.Errorf("cassandra migrator: execute %s: %w", name, err)
			}
		}
		if err := sess.Query(
			"INSERT INTO schema_migrations (name, checksum, applied_at) VALUES (?, ?, ?)",
			name, sum, time.Now().UTC(),
		).ExecContext(ctx); err != nil {
			return fmt.Errorf("cassandra migrator: record %s: %w", name, err)
		}
	}
	return nil
}

func (m *Migrator) Status(ctx context.Context) (string, error) {
	sess, err := m.cfg.clusterConfig().CreateSession()
	if err != nil {
		return "", fmt.Errorf("cassandra migrator: connect: %w", err)
	}
	defer sess.Close()

	if err := sess.Query(createMigrationsTableCQL).ExecContext(ctx); err != nil {
		return "", fmt.Errorf("cassandra migrator: ensure schema_migrations: %w", err)
	}
	applied, err := loadAppliedMigrations(ctx, sess)
	if err != nil {
		return "", err
	}
	files, err := listCQLFiles(m.fsys)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, name := range files {
		state := "pending"
		if _, ok := applied[name]; ok {
			state = "applied"
		}
		fmt.Fprintf(&b, "%-10s %s\n", state, name)
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func loadAppliedMigrations(ctx context.Context, sess *gocql.Session) (map[string]string, error) {
	out := map[string]string{}
	iter := sess.Query("SELECT name, checksum FROM schema_migrations").IterContext(ctx)
	var name, sum string
	for iter.Scan(&name, &sum) {
		out[name] = sum
	}
	if err := iter.Close(); err != nil {
		return nil, fmt.Errorf("cassandra migrator: query schema_migrations: %w", err)
	}
	return out, nil
}

func listCQLFiles(fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("cassandra migrator: read dir: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(path.Ext(e.Name()), ".cql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func splitCQLStatements(src string) []string {
	var cleaned strings.Builder
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--") || strings.HasPrefix(trimmed, "//") {
			continue
		}
		cleaned.WriteString(line)
		cleaned.WriteByte('\n')
	}
	parts := strings.Split(cleaned.String(), ";")
	var stmts []string
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s != "" {
			stmts = append(stmts, s)
		}
	}
	return stmts
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
