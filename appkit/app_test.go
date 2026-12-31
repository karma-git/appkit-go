package appkit

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type fakeComponent struct {
	name     string
	log      *[]string
	startErr error
	readyErr error
}

func (f *fakeComponent) Name() string { return f.name }
func (f *fakeComponent) Start(context.Context) error {
	*f.log = append(*f.log, "start:"+f.name)
	return f.startErr
}
func (f *fakeComponent) Stop(context.Context) error {
	*f.log = append(*f.log, "stop:"+f.name)
	return nil
}
func (f *fakeComponent) Ready(context.Context) error { return f.readyErr }

type fakeMigrator struct {
	name   string
	upCall int
}

func (m *fakeMigrator) Name() string                           { return m.name }
func (m *fakeMigrator) Up(context.Context) error               { m.upCall++; return nil }
func (m *fakeMigrator) Status(context.Context) (string, error) { return "applied: 1", nil }

func TestAppLifecycleOrderAndRollback(t *testing.T) {
	var order []string
	app := New(Options{Name: "test", ShutdownTimeout: 2 * time.Second})
	app.Register(
		&fakeComponent{name: "db", log: &order},
		&fakeComponent{name: "rpc", log: &order},
	)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()

	if err := app.Run(ctx); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	want := []string{"start:db", "start:rpc", "stop:rpc", "stop:db"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("lifecycle order = %v, want %v", order, want)
	}
	if err := app.Ready(context.Background()); err == nil {
		t.Fatal("expected Ready to fail after shutdown")
	}

	// Rollback on start failure
	var rollbackOrder []string
	app2 := New(Options{Name: "test-fail", ShutdownTimeout: 2 * time.Second})
	app2.Register(
		&fakeComponent{name: "db", log: &rollbackOrder},
		&fakeComponent{name: "broken", log: &rollbackOrder, startErr: errors.New("boom")},
	)
	if err := app2.Run(context.Background()); err == nil {
		t.Fatal("expected error from broken component")
	}
	wantRollback := []string{"start:db", "start:broken", "stop:db"}
	if !reflect.DeepEqual(rollbackOrder, wantRollback) {
		t.Fatalf("rollback order = %v, want %v", rollbackOrder, wantRollback)
	}
}

func TestAppCLIMigrate(t *testing.T) {
	var buf bytes.Buffer
	app := New(Options{Name: "test", Stdout: &buf})
	m := &fakeMigrator{name: "postgres"}
	app.RegisterMigrator(m)

	if err := app.RunCLI(context.Background(), []string{"migrate", "up"}); err != nil {
		t.Fatalf("migrate up failed: %v", err)
	}
	if m.upCall != 1 {
		t.Fatalf("expected 1 Up call, got %d", m.upCall)
	}

	if err := app.RunCLI(context.Background(), []string{"migrate", "status"}); err != nil {
		t.Fatalf("migrate status failed: %v", err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("applied: 1")) {
		t.Fatalf("unexpected migrate status output: %q", buf.String())
	}
}
