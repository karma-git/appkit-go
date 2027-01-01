package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/karma-git/appkit-go/appkit"
)

func TestSequenceReset(t *testing.T) {
	for _, mode := range []string{"empty", "slow", "retry"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := Credentials{synthetic}.Poller()
				var offsets, handled []int64
				start := time.Now()
				p.transport = transport(func(r *http.Request) (*http.Response, error) {
					var in struct{ Offset int64 }
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						t.Fatal(err)
					}
					offsets = append(offsets, in.Offset)
					if len(offsets) == 1 {
						return response(200, `{"ok":true,"result":[{"update_id":1000},{"update_id":1000}]}`)
					}
					if len(offsets) == 2 && mode == "retry" {
						return response(429, `{"parameters":{"retry_after":86400}}`)
					}
					if mode == "empty" && time.Since(start) < 7*24*time.Hour+time.Minute {
						if len(offsets) > 2 {
							if in.Offset != 0 {
								t.Fatal("stale confirmation offset")
							}
							// Only retain the first empty confirmation in the trace.
							offsets = offsets[:2]
						}
						time.Sleep(25 * time.Second)
						return response(200, `{"ok":true,"result":[]}`)
					}
					if len(handled) == 1 && len(offsets) <= 3 {
						return response(200, `{"ok":true,"result":[{"update_id":12}]}`)
					}
					return response(401, "")
				})
				err := p.Run(t.Context(), func(_ context.Context, u Update) error {
					handled = append(handled, u.ID)
					if mode == "slow" && u.ID == 1000 {
						time.Sleep(7 * 24 * time.Hour)
					}
					return nil
				})
				want := map[string][]int64{"empty": {0, 1001, 0, 13}, "slow": {0, 0, 13}, "retry": {0, 1001, 0, 13}}
				if err != ErrRequest || !slices.Equal(handled, []int64{1000, 12}) || !slices.Equal(offsets, want[mode]) {
					t.Fatalf("offsets %v handled %v", offsets, handled)
				}
			})
		})
	}
}

func TestFailedDelivery(t *testing.T) {
	p := Credentials{synthetic}.Poller()
	calls := 0
	p.transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls > 1 {
			t.Fatal("confirmed failed work")
		}
		return response(200, `{"ok":true,"result":[{"update_id":7},{"update_id":8}]}`)
	})
	err := p.Run(t.Context(), func(_ context.Context, u Update) error {
		if u.ID != 7 {
			t.Fatal("skipped failed work")
		}
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("lost cancellation")
	}
}

func TestManagedFailure(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	p := Credentials{synthetic}.Poller()
	p.transport = transport(func(*http.Request) (*http.Response, error) {
		return response(200, `{"ok":true,"result":[{"update_id":1,"message":{"text":"private-input"}}]}`)
	})
	app := appkit.New(appkit.Options{})
	app.Register(p.Receiver(func(_ context.Context, u Update) error {
		_, err := strconv.Atoi(u.Message.Text)
		return errors.Join(err, &RateLimit{time.Second}, context.Canceled)
	}))
	err := app.Run(t.Context())
	var parse *strconv.NumError
	var rate *RateLimit
	if !errors.As(err, &parse) || !errors.As(err, &rate) || !errors.Is(err, context.Canceled) {
		t.Fatal("lost typed cause")
	}
	if !strings.Contains(logs.String(), "component failed") || strings.Contains(logs.String(), "private-input") || strings.Contains(err.Error(), "private-input") {
		t.Fatal("unsafe managed failure")
	}
}

type stalled struct{ ctx context.Context }

func (s stalled) Read([]byte) (int, error) { <-s.ctx.Done(); return 0, s.ctx.Err() }

func TestBodyDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		tr := transport(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(stalled{r.Context()})}, nil
		})
		c := Credentials{synthetic}
		s := c.Sender()
		s.transport = tr
		err := s.Send(t.Context(), Message{})
		if calls != 1 || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("send attempts %d error %v", calls, err)
		}
		p := c.Poller()
		p.transport = tr
		err = p.Run(t.Context(), ignoreUpdate)
		if calls != 5 || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("poll attempts %d error %v", calls-1, err)
		}
	})
}

func TestStructuredDiagnostics(t *testing.T) {
	var u Update
	if err := json.Unmarshal([]byte(`{"message":{"text":"private-input","from":{"id":987654}}}`), &u); err != nil {
		t.Fatal(err)
	}
	m := Message{ChatID: 987654, Text: "private-input"}
	data, _ := json.Marshal(m)
	if string(data) != `{"chat_id":987654,"text":"private-input"}` {
		t.Fatal("wire encoding changed")
	}
	var b bytes.Buffer
	for _, handler := range []slog.Handler{slog.NewTextHandler(&b, nil), slog.NewJSONHandler(&b, nil)} {
		b.Reset()
		slog.New(handler).Info("event", "update", u, "message", m, "identity", Identity{UserID: 987654}, "credentials", Credentials{synthetic})
		if strings.Contains(b.String(), "private-input") || strings.Contains(b.String(), "987654") || strings.Contains(b.String(), synthetic) {
			t.Error("unsafe structured output")
		}
	}
}

func TestRedeliveryAfterEmptyConfirmation(t *testing.T) {
	p := Credentials{synthetic}.Poller()
	calls, effects := 0, 0
	p.transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		switch calls {
		case 1, 3:
			return response(200, `{"ok":true,"result":[{"update_id":9}]}`)
		case 2:
			return response(200, `{"ok":true,"result":[]}`)
		default:
			return response(401, "")
		}
	})
	err := p.Run(t.Context(), func(context.Context, Update) error { effects++; return nil })
	if err != ErrRequest || effects != 1 || calls != 4 {
		t.Fatal("duplicate delivery")
	}
}

func TestInvalidBodyStopsPolling(t *testing.T) {
	for _, body := range []string{"{", strings.Repeat(" ", 2<<20) + `{"ok":true,"result":[]}`} {
		p := Credentials{synthetic}.Poller()
		called := false
		p.transport = transport(func(*http.Request) (*http.Response, error) {
			if called {
				t.Fatal("retried invalid body")
			}
			called = true
			return response(200, body)
		})
		if err := p.Run(t.Context(), ignoreUpdate); err != ErrRequest {
			t.Fatal("expected invalid response")
		}
	}
}
