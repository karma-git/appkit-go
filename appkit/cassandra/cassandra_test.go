package cassandra

import (
	"context"
	"testing"
	"testing/fstest"

	gocql "github.com/apache/cassandra-gocql-driver/v2"
	"github.com/karma-git/appkit-go/appkit/config"
)

func TestLoadConfigAndReadinessBeforeStart(t *testing.T) {
	env := map[string]string{
		"CASSANDRA_HOSTS":       "192.0.2.1, 192.0.2.2",
		"CASSANDRA_KEYSPACE":    "events",
		"CASSANDRA_CONSISTENCY": "one",
	}
	l := config.NewLoaderWithLookup(func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	})
	cfg := LoadConfig(l)
	if err := l.Err(); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.Hosts) != 2 || cfg.Keyspace != "events" || cfg.Consistency != gocql.One {
		t.Fatalf("unexpected config: %+v", cfg)
	}

	c := NewClient(cfg)
	if err := c.Ready(context.Background()); err == nil {
		t.Fatal("expected Ready to fail before Start")
	}
}

func TestCQLMigrationHelpers(t *testing.T) {
	fsys := fstest.MapFS{
		"00002_idx.cql":  &fstest.MapFile{Data: []byte("-- comment\nCREATE INDEX ON t (a);\n")},
		"00001_init.cql": &fstest.MapFile{Data: []byte("CREATE TABLE t (id text PRIMARY KEY, a text);\n// c2\nALTER TABLE t ADD b int;\n")},
		"README.md":      &fstest.MapFile{Data: []byte("ignore me")},
	}
	files, err := listCQLFiles(fsys)
	if err != nil {
		t.Fatalf("listCQLFiles: %v", err)
	}
	if len(files) != 2 || files[0] != "00001_init.cql" || files[1] != "00002_idx.cql" {
		t.Fatalf("unexpected files: %v", files)
	}
	stmts := splitCQLStatements(string(fsys["00001_init.cql"].Data))
	if len(stmts) != 2 {
		t.Fatalf("got %d statements, want 2: %v", len(stmts), stmts)
	}
}
