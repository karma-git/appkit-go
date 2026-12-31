package outbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/karma-git/appkit-go/appkit/postgres"
)

type countingPublisher struct {
	publisher
	calls atomic.Int32
}

func (p *countingPublisher) Publish(context.Context, Message) error {
	p.calls.Add(1)
	return nil
}

// Exercise pgx authentication and LISTEN over in-memory PostgreSQL sessions.
// Fake time covers the retry delay and distinguishes polling from notifications.
func TestRelayListen(t *testing.T) {
	for _, mode := range []postgres.AuthMode{postgres.AuthModeIAM, postgres.AuthModePassword} {
		t.Run(string(mode), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				testListenSession(t, mode)
			})
		})
	}
}

func testListenSession(t *testing.T, mode postgres.AuthMode) {
	var signs atomic.Int32
	cfg := postgres.Config{
		Host: "127.0.0.1", Database: "orders", User: "relay", MaxConns: 1,
		Password: rand.Text(), AuthMode: mode, AWSRegion: "us-east-1", SSLMode: "require",
		IAMTokenBuilder: func(context.Context, string, string, string) (string, error) {
			n := signs.Add(1)
			if n == 3 {
				return "", errors.New("signer unavailable")
			}
			return fmt.Sprintf("token-%d", n), nil
		},
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	pc, err := cfg.BuildPoolConfig(t.Context())
	check(err)
	// Only the in-memory pipe bypasses TLS. Keep the actual IAM hook.
	pc.ConnConfig.TLSConfig = nil
	originalPassword := pc.ConnConfig.Password
	sessions := make(chan net.Conn, 1)
	pc.ConnConfig.DialFunc = func(_ context.Context, network, _ string) (net.Conn, error) {
		if network == "pipe" {
			return nil, net.ErrClosed
		} // pgx cancel request after disconnect
		client, server := net.Pipe()
		sessions <- server
		return client, nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), pc)
	check(err)
	defer pool.Close()

	accept := func(generation int) (net.Conn, *pgproto3.Backend) {
		t.Helper()
		var c net.Conn
		select {
		case c = <-sessions:
		case <-time.After(12 * time.Second):
			t.Fatal("missing connection attempt")
		}

		t.Cleanup(func() { _ = c.Close() })
		b := pgproto3.NewBackend(c, c)
		_, err := b.ReceiveStartupMessage()
		check(err)
		check(b.SetAuthType(pgproto3.AuthTypeCleartextPassword))
		b.Send(&pgproto3.AuthenticationCleartextPassword{})
		check(b.Flush())
		msg, err := b.Receive()
		check(err)
		want := cfg.Password
		if mode == postgres.AuthModeIAM {
			want = fmt.Sprintf("token-%d", generation)
		}
		if p, ok := msg.(*pgproto3.PasswordMessage); !ok || p.Password != want {
			t.Fatal("missing or expired credential")
		}
		b.Send(&pgproto3.AuthenticationOk{})
		b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		check(b.Flush())
		return c, b
	}
	acquired := make(chan error, 1)
	go func() {
		conn, err := pool.Acquire(t.Context())
		if err == nil {
			conn.Release()
		}
		acquired <- err
	}()
	app, _ := accept(1)
	defer app.Close()
	check(<-acquired)

	db := &testPool{Pool: pool}
	pub := &countingPublisher{}
	r := testRelay(t, pub)
	r.pool = func() relayDB { return db }
	r.cfg.Listen = true
	r.cfg.BatchSize = 3 // Two claims followed by an empty poll.
	r.cfg.PollInterval = time.Second
	check(r.Start(t.Context()))
	defer r.Stop(t.Context())
	subscribe := func(generation int) (net.Conn, *pgproto3.Backend) {
		t.Helper()
		c, b := accept(generation)
		msg, err := b.Receive()
		check(err)
		if q, ok := msg.(*pgproto3.Query); !ok || q.String != "LISTEN "+r.table {
			t.Fatal("missing LISTEN")
		}
		b.Send(&pgproto3.CommandComplete{CommandTag: []byte("LISTEN")})
		b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		check(b.Flush())
		synctest.Wait()
		before := pub.calls.Load()
		b.Send(&pgproto3.NotificationResponse{Channel: defaultTable})
		check(b.Flush())
		synctest.Wait()
		if pub.calls.Load() != before+2 {
			t.Fatal("notification did not trigger a batch")
		}
		return c, b
	}
	first, _ := subscribe(2)
	before := pub.calls.Load()
	check(first.Close())
	time.Sleep(2 * time.Second)
	synctest.Wait()
	if pub.calls.Load() <= before || r.Ready(t.Context()) != nil {
		t.Fatal("polling stopped during outage")
	}
	if mode == postgres.AuthModeIAM {
		time.Sleep(4 * time.Second)
		synctest.Wait()
		if signs.Load() != 3 || len(sessions) != 0 {
			t.Fatal("failed signing must prevent dialing")
		}
	}
	last, backend := subscribe(4)
	defer last.Close()
	if pool.Stat().IdleConns() != 1 || pool.Config().ConnConfig.Password != originalPassword {
		t.Fatal("listener modified the application pool")
	}
	start := time.Now()
	stopped := make(chan error, 1)
	go func() { stopped <- r.Stop(t.Context()) }()
	msg, err := backend.Receive()
	check(err)
	if _, ok := msg.(*pgproto3.Terminate); !ok {
		t.Fatal("listener session not terminated")
	}
	check(<-stopped)
	if time.Since(start) >= time.Second {
		t.Fatal("slow listener shutdown")
	}
	assertStopped(t, r)
}
