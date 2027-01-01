package telegram

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/karma-git/appkit-go/appkit/config"
)

const synthetic = "123:synthetic"

func signed(id, ts int64) string {
	data := fmt.Sprintf("auth_date=%d", ts)
	if id != 0 {
		data += fmt.Sprintf("\nuser={\"id\":%d}", id)
	}
	key := hmac.New(sha256.New, []byte("WebAppData"))
	key.Write([]byte(synthetic))
	hash := hmac.New(sha256.New, key.Sum(nil))
	hash.Write([]byte(data))
	return fmt.Sprintf("hash=%x&", hash.Sum(nil)) + strings.ReplaceAll(strings.ReplaceAll(data, "\n", "&"), "{", "%7B")
}

func TestVerifierOnly(t *testing.T) {
	path := t.TempDir() + "/token"
	if err := os.WriteFile(path, []byte(synthetic), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(config.NewLoaderWithLookup(func(k string) (string, bool) { return path, k == "TELEGRAM_BOT_TOKEN_FILE" }))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	raw := signed(42, now)
	if id, err := c.Verify(raw); err != nil || id.UserID != 42 {
		t.Fatal("valid login rejected")
	}
	for _, bad := range []string{"", signed(0, now), signed(42, now-301), signed(42, now+60), raw + "&user=x", raw + "&extra=tampered", "user=42"} {
		if _, err := c.Verify(bad); err != ErrLogin {
			t.Fatal("invalid login accepted")
		}
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestSenderOnly(t *testing.T) {
	c := Credentials{synthetic}
	s := c.Sender()
	calls := 0
	s.transport = transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return response(429, `{"parameters":{"retry_after":3}}`)
		}
		return nil, errors.New(r.URL.String() + " private-text 123456 raw-login")
	})
	m := Message{ChatID: 123456, Text: "private-text"}
	var rate *RateLimit
	if !errors.As(s.Send(t.Context(), m), &rate) || rate.RetryAfter != 3*time.Second || calls != 1 {
		t.Fatal("rate limit")
	}
	if err := s.Send(t.Context(), m); err != errTransient || calls != 2 || fmt.Sprint(c) != "[redacted]" {
		t.Fatal("unsafe or repeated request")
	}
}

func TestPolling(t *testing.T) {
	for _, limited := range []bool{false, true} {
		p := Credentials{synthetic}.Poller()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		entered := make(chan struct{})
		p.transport = transport(func(r *http.Request) (*http.Response, error) {
			if _, ok := r.Context().Deadline(); !ok {
				t.Error("unbounded request")
			}
			close(entered)
			if limited {
				return response(429, `{"parameters":{"retry_after":60}}`)
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		done := make(chan error, 1)
		go func() { done <- p.Run(ctx, ignoreUpdate) }()
		<-entered
		if err := p.Run(ctx, ignoreUpdate); err == nil {
			t.Fatal("concurrent poll")
		}
		cancel()
		if err := <-done; err != context.Canceled {
			t.Fatal(err)
		}
	}
}

func TestGreekDrill(t *testing.T) {
	c := Credentials{synthetic}
	p := newPilot(c)
	if p.bind(42, "other") || p.links[42] != "learner" || p.links[43] != "other" {
		t.Fatal("binding conflict")
	}
	request := func(method, path, token, body string, status int, want string) string {
		t.Helper()
		r := httptest.NewRequest(method, "/api/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		got := strings.TrimSpace(w.Body.String())
		if w.Code != status || w.Header().Get("Content-Type") != "application/json" || want != "" && want != got {
			t.Fatalf("%s %s: status %d, expected %d or body mismatch", method, path, w.Code, status)
		}
		return got
	}
	login := func(mode, raw string, status int) string {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"mode": mode, "raw": raw})
		want := "null"
		if status == 200 {
			want = ""
		}
		got := request("POST", "session", "", string(body), status, want)
		var session map[string]string
		if json.Unmarshal([]byte(got), &session) != nil || status == 200 && (len(session) != 1 || session["token"] == "") {
			t.Fatal("bad token response")
		}
		return session["token"]
	}
	answers := func(method, token, body string, status int, want string) {
		t.Helper()
		request(method, "answers", token, body, status, want)
	}
	const empty = `{"attempt":1,"scores":[]}`
	const one = `{"attempt":1,"scores":[1]}`
	const two = `{"attempt":1,"scores":[1,0]}`
	const first = `{"attempt":1,"step":0,"choice":1}`
	const reset = `{"attempt":1}`
	const cleared = `{"attempt":2,"scores":[]}`
	now := time.Now().Unix()
	raw := signed(42, now)
	var sent []string
	s := c.Sender()
	s.transport = transport(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/sendMessage") {
			t.Fatal("wrong method")
		}
		data, _ := io.ReadAll(r.Body)
		sent = append(sent, string(data))
		return response(200, `{"ok":true}`)
	})
	command := func(id int, text string) string {
		return fmt.Sprintf(`{"update_id":%d,"message":{"chat":{"type":"private","id":42},"from":{"id":42},"text":%q}}`, id, text)
	}
	playLesson := func() {
		t.Helper()
		mini := login("telegram", raw, 200)
		q, _ := url.ParseQuery(raw)
		login("telegram", q.Encode(), 401)
		login("telegram", "", 401)
		login("telegram", signed(42, now-500), 401)
		login("telegram", raw+"&x=y", 401)
		login("telegram", signed(44, now), 403)
		login("telegram", signed(44, now), 401)
		answers("GET", mini, "", 200, empty)
		answers("POST", mini, first, 200, one)
		web, mobile, other := login("browser", "", 200), login("mobile", "", 200), login("telegram", signed(43, now), 200)
		if len(p.sessions) != 4 {
			t.Fatal("shared token")
		}
		answers("POST", mini, first, 200, one)
		answers("GET", web, "", 200, one)
		answers("GET", mobile, "", 200, one)
		answers("GET", other, "", 200, empty)
		answers("POST", other, `{"attempt":1,"step":0,"choice":0}`, 200, `{"attempt":1,"scores":[0]}`)
		answers("DELETE", other, `{"attempt":1,"account":"learner"}`, 400, "null")
		answers("DELETE", other, reset, 200, cleared)
		answers("GET", mini, "", 200, one)
		answers("POST", web, `{"attempt":1,"step":0,"choice":2}`, 409, "null")
		answers("POST", web, `{"attempt":1,"step":2,"choice":2}`, 409, "null")
		answers("POST", mobile, `{"attempt":1,"step":1,"choice":2}`, 200, two)
		answers("POST", mini, first, 200, two)
	}
	poll := c.Poller()
	calls := 0
	poll.transport = transport(func(r *http.Request) (*http.Response, error) {
		var input struct{ Offset int }
		if json.NewDecoder(r.Body).Decode(&input) != nil || !strings.HasSuffix(r.URL.Path, "/getUpdates") {
			t.Fatal("bad poll")
		}
		calls++
		switch calls {
		case 1:
			return response(200, `{"ok":true,"result":[`+command(1, "/start")+","+command(2, "/lesson")+","+command(2, "/lesson")+"]}")
		case 2:
			if input.Offset != 3 || len(sent) != 2 || !strings.Contains(sent[1], `"web_app":{"url":"https://lesson.invalid/lesson/start"}`) {
				t.Fatal("launch or duplicate")
			}
			playLesson()
			return response(200, `{"ok":true,"result":[`+command(3, "/progress")+","+command(4, "/reset")+","+strings.Replace(command(5, "/progress"), "private", "group", 1)+","+strings.ReplaceAll(command(6, "/progress"), "42", "44")+"]}")
		default:
			if input.Offset != 7 {
				t.Fatal("wrong offset")
			}
			return response(401, "")
		}
	})
	err := poll.Run(t.Context(), func(ctx context.Context, u Update) error { return p.command(ctx, s, u) })
	if err != ErrRequest || calls != 3 || len(sent) != 3 || !strings.Contains(sent[2], "Attempt 1: [1 0]") {
		t.Fatal("progress or acknowledgement")
	}
	if p.remind(t.Context(), s, "learner") != nil || p.remind(t.Context(), s, "other") == nil || len(sent) != 4 || !strings.Contains(sent[3], `"chat_id":42`) {
		t.Fatal("consent")
	}
	web := login("browser", "", 200)
	answers("GET", web, "", 200, two)
	answers("GET", "", "", 401, "null")
	answers("POST", "fake", first, 401, "null")
	answers("DELETE", "", reset, 401, "null")
	answers("PUT", web, "", 405, "null")
	answers("POST", web, "{", 400, "null")
	answers("POST", web, strings.Repeat("x", 16001), 413, "null")
	answers("POST", web, `{"attempt":1,"step":2,"choice":2}`, 200, `{"attempt":1,"scores":[1,0,1]}`)
	answers("DELETE", web, reset, 200, cleared)
	answers("DELETE", web, reset, 409, "null")
	answers("POST", web, first, 409, "null")
	answers("GET", web, "", 200, cleared)
}

func TestRetryBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := Credentials{synthetic}.Poller()
		calls := 0
		p.transport = transport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return response(429, `{"parameters":{"retry_after":8}}`)
			}
			return response(503, "unavailable")
		})
		start := time.Now()
		if err := p.Run(t.Context(), ignoreUpdate); err != errTransient || calls != 4 || time.Since(start) != 14*time.Second {
			t.Fatal("unexpected retry policy")
		}
	})
}

func TestReceiverShutdown(t *testing.T) {
	p := Credentials{synthetic}.Poller()
	entered := make(chan struct{})
	p.transport = transport(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	receiver := p.Receiver(func(context.Context, Update) error { return nil })
	if err := receiver.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := receiver.Stop(ctx); err != nil || receiver.Err() != nil || receiver.Ready(ctx) == nil {
		t.Fatal("shutdown failed")
	}
	select {
	case <-receiver.Done():
	default:
		t.Fatal("worker still running")
	}
}
func ignoreUpdate(context.Context, Update) error { return nil }
