package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

// Update exposes the message fields used for product routing.
type Update struct {
	ID      int64 `json:"update_id"`
	Message *struct {
		Text string
		From struct{ ID int64 }
		Chat struct {
			ID   int64
			Type string
		}
	}
}

type Message struct {
	ChatID    int64  `json:"chat_id"`
	Text      string `json:"text"`
	LessonURL string `json:"-"`
}

type api struct {
	credentials Credentials
	transport   http.RoundTripper
}
type Sender struct{ api }
type Poller struct {
	api
	running atomic.Bool
}

func (c Credentials) Sender() *Sender { return &Sender{api{c, nil}} }
func (c Credentials) Poller() *Poller { return &Poller{api: api{c, nil}} }

var ErrRequest = errors.New("telegram: request failed")
var errTransient = errors.New("telegram: temporary failure")

type RateLimit struct{ RetryAfter time.Duration }

func (*RateLimit) Error() string { return "telegram: rate limited" }

func (a api) call(ctx context.Context, method string, input, output any) error {
	if a.credentials.token == "" {
		return ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	body, err := json.Marshal(input)
	if err != nil {
		return ErrRequest
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.telegram.org/bot"+a.credentials.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return ErrRequest
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: a.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errTransient
	}
	defer res.Body.Close()
	var envelope struct {
		OK         bool
		Result     json.RawMessage
		Code       int `json:"error_code"`
		Parameters struct {
			Delay int64 `json:"retry_after"`
		}
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if len(data) > limit {
		return ErrRequest
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errTransient
	}
	decode := json.Unmarshal(data, &envelope)
	if res.StatusCode == 429 || envelope.Code == 429 {
		d := envelope.Parameters.Delay
		if d <= 0 || d > 86400 {
			return ErrRequest
		}
		return &RateLimit{time.Duration(d) * time.Second}
	}
	if res.StatusCode >= 500 {
		return errTransient
	}
	if decode != nil || res.StatusCode != 200 || !envelope.OK {
		return ErrRequest
	}
	if output != nil && json.Unmarshal(envelope.Result, output) != nil {
		return ErrRequest
	}
	return nil
}

// Send makes one attempt. Callers authorize recipients and check consent.
func (s *Sender) Send(ctx context.Context, m Message) error {
	payload := map[string]any{"chat_id": m.ChatID, "text": m.Text}
	if m.LessonURL != "" {
		payload["reply_markup"] = map[string]any{"inline_keyboard": [][]any{{map[string]any{"text": "Open lesson", "web_app": map[string]string{"url": m.LessonURL}}}}}
	}
	return s.call(ctx, "sendMessage", payload, nil)
}

// Run handles updates serially. A successful handler permits acknowledgement
// on the next poll. Handlers must honor cancellation and tolerate redelivery.
func (p *Poller) Run(ctx context.Context, handle func(context.Context, Update) error) error {
	if handle == nil {
		return errors.New("telegram: missing handler")
	}
	if !p.running.CompareAndSwap(false, true) {
		return errors.New("telegram: already polling")
	}
	defer p.running.Store(false)
	// Keep acknowledgement separate from local duplicate suppression.
	// Telegram retains updates for at most a day. Age from request start
	// so handler latency and retry waits cannot extend the old sequence.
	var offset, next int64
	var expires time.Time
	retries := 0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		started := time.Now()
		if !started.Before(expires) {
			offset, next = 0, 0
		}
		var batch []Update
		err := p.call(ctx, "getUpdates", map[string]any{"offset": offset, "timeout": 25, "limit": 20, "allowed_updates": []string{"message"}}, &batch)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if retries >= 3 {
				return err
			}
			delay := time.Second << retries
			var rate *RateLimit
			if errors.As(err, &rate) {
				delay = max(delay, rate.RetryAfter)
			} else if err != errTransient && err != context.DeadlineExceeded {
				return err
			}
			retries++
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
			continue
		}
		retries = 0
		// A successful empty poll already confirmed the previous batch.
		offset = 0
		for _, u := range batch {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if u.ID < next {
				offset = next
				continue
			}
			if err := handle(ctx, u); err != nil {
				return err
			}
			next = u.ID + 1
			offset = next
			expires = started.Add(24 * time.Hour)
		}
	}
}
