package telegram

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// All state, including synthetic sign-in, exists only during a test.
type pilot struct {
	sync.Mutex
	Credentials
	links    map[int64]string
	sessions map[string]string
	used     map[[32]byte]bool
	accounts map[string]*history
}

type history struct {
	Attempt      int   `json:"attempt"`
	Scores       []int `json:"scores"`
	choices      []int
	reminderChat int64
}

func newPilot(c Credentials) *pilot {
	p := &pilot{Credentials: c, links: map[int64]string{}, sessions: map[string]string{}, used: map[[32]byte]bool{}, accounts: map[string]*history{
		"learner": {Attempt: 1, Scores: []int{}, reminderChat: 42},
		"other":   {Attempt: 1, Scores: []int{}},
	}}
	p.bind(42, "learner")
	p.bind(43, "other")
	return p
}

// Static setup only. No linking route exists.
func (p *pilot) bind(id int64, account string) bool {
	if p.links[id] != "" || p.accounts[account] == nil {
		return false
	}
	p.links[id] = account
	return true
}

func (p *pilot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.Lock()
	defer p.Unlock()
	status, result := p.route(w, r)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(result)
}

func decode(w http.ResponseWriter, r *http.Request, dst any) int {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16000))
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		return 413
	}
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if err != nil || d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		return 400
	}
	return 0
}

func (p *pilot) route(w http.ResponseWriter, r *http.Request) (int, any) {
	if r.URL.Path == "/api/session" {
		if r.Method != "POST" {
			return 405, nil
		}
		var in struct {
			Mode string
			Raw  *string
		}
		if status := decode(w, r, &in); status != 0 {
			return status, nil
		}
		if in.Raw == nil {
			return 401, nil
		}
		var account string
		switch in.Mode {
		case "browser", "mobile":
			if *in.Raw != "" {
				return 401, nil
			}
			account = "learner"
		case "telegram":
			identity, err := p.Verify(*in.Raw)
			if err != nil || p.used[identity.ReplayKey] {
				return 401, nil
			}
			account = p.links[identity.UserID]
			if account == "" {
				return 403, nil
			}
			p.used[identity.ReplayKey] = true
		default:
			return 401, nil
		}
		token := rand.Text()
		p.sessions[token] = account
		return 200, map[string]string{"token": token}
	}
	if r.URL.Path != "/api/answers" {
		return 404, nil
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	h := p.accounts[p.sessions[token]]
	if !ok || h == nil {
		return 401, nil
	}
	switch r.Method {
	case "GET":
		return 200, h
	case "DELETE":
		var in struct{ Attempt int }
		if status := decode(w, r, &in); status != 0 {
			return status, nil
		}
		if in.Attempt < 1 {
			return 400, nil
		}
		if in.Attempt != h.Attempt {
			return 409, nil
		}
		h.Attempt++
		h.Scores = []int{}
		h.choices = nil
	case "POST":
		var in struct {
			Attempt      int
			Step, Choice *int
		}
		if status := decode(w, r, &in); status != 0 {
			return status, nil
		}
		if in.Attempt < 1 || in.Step == nil || in.Choice == nil {
			return 400, nil
		}
		return h.answer(in.Attempt, *in.Step, *in.Choice)
	default:
		return 405, nil
	}
	return 200, h
}

func (h *history) answer(attempt, step, choice int) (int, any) {
	correct := []int{1, 0, 2}
	if step < 0 || step >= len(correct) || choice < 0 || choice > 2 {
		return 400, nil
	}
	if attempt != h.Attempt || step > len(h.choices) {
		return 409, nil
	}
	if step < len(h.choices) {
		if h.choices[step] != choice {
			return 409, nil
		}
		return 200, h
	}
	score := 0
	if correct[step] == choice {
		score = 1
	}
	h.choices = append(h.choices, choice)
	h.Scores = append(h.Scores, score)
	return 200, h
}

func (p *pilot) command(ctx context.Context, s *Sender, u Update) error {
	m := u.Message
	if m == nil || m.Chat.Type != "private" || m.From.ID <= 0 || m.From.ID != m.Chat.ID {
		return nil
	}
	reply := Message{ChatID: m.Chat.ID}
	switch m.Text {
	case "/start":
		reply.Text = "Greek Drill: /lesson or /progress"
	case "/lesson":
		reply.Text = "Greek Drill"
		reply.LessonURL = "https://lesson.invalid/lesson/start"
	case "/progress":
		p.Lock()
		h := p.accounts[p.links[m.From.ID]]
		if h != nil {
			reply.Text = fmt.Sprintf("Attempt %d: %v", h.Attempt, h.Scores)
		}
		p.Unlock()
		if reply.Text == "" {
			return nil
		}
	default:
		return nil
	}
	return s.Send(ctx, reply)
}

func (p *pilot) remind(ctx context.Context, s *Sender, account string) error {
	p.Lock()
	h := p.accounts[account]
	var chat int64
	if h != nil {
		chat = h.reminderChat
	}
	p.Unlock()
	if chat == 0 {
		return errors.New("no consent")
	}
	return s.Send(ctx, Message{ChatID: chat, Text: "Ready for Greek Drill?"})
}
