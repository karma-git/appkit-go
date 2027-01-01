// Package telegram provides independent Bot API and Mini App capabilities.
package telegram

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/karma-git/appkit-go/appkit/config"
)

var (
	ErrLogin     = errors.New("telegram: invalid login")
	field        = regexp.MustCompile("^[a-zA-Z0-9_]+$")
	tokenPattern = regexp.MustCompile("^[0-9]+:[a-zA-Z0-9_-]+$")
)

// Credentials holds a secret loaded only on explicit request.
type Credentials struct{ token string }

func (Credentials) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("[redacted]")) }

func Load(l *config.Loader) (Credentials, error) {
	token := l.RequiredSecret("TELEGRAM_BOT_TOKEN")
	if l.Err() != nil || !tokenPattern.MatchString(token) {
		return Credentials{}, errors.New("telegram: invalid credentials")
	}
	return Credentials{token}, nil
}

// Identity is evidence for a product session exchange. Atomically consume
// ReplayKey once through the entire freshness window before issuing a session.
type Identity struct {
	UserID    int64
	ReplayKey [32]byte
}

// Verify accepts signed Mini App data up to five minutes old.
func (c Credentials) Verify(raw string) (Identity, error) {
	if c.token == "" || len(raw) > 16384 {
		return Identity{}, ErrLogin
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return Identity{}, ErrLogin
	}
	var lines []string
	for k, v := range q {
		if len(v) != 1 || !field.MatchString(k) || strings.ContainsAny(v[0], "\r\n") {
			return Identity{}, ErrLogin
		}
		if k != "hash" {
			lines = append(lines, k+"="+v[0])
		}
	}
	sort.Strings(lines)
	secret := hmac.New(sha256.New, []byte("WebAppData"))
	secret.Write([]byte(c.token))
	mac := hmac.New(sha256.New, secret.Sum(nil))
	mac.Write([]byte(strings.Join(lines, "\n")))
	digest := mac.Sum(nil)
	supplied, err := hex.DecodeString(q.Get("hash"))
	if err != nil || !hmac.Equal(supplied, digest) {
		return Identity{}, ErrLogin
	}
	ts, err := strconv.ParseInt(q.Get("auth_date"), 10, 64)
	now := time.Now().Unix()
	var user struct{ ID int64 }
	if err != nil || ts > now || ts < now-300 || json.Unmarshal([]byte(q.Get("user")), &user) != nil || user.ID <= 0 {
		return Identity{}, ErrLogin
	}
	return Identity{user.ID, [32]byte(digest)}, nil
}

func (Identity) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("[redacted]")) }
func (Update) Format(s fmt.State, _ rune)   { _, _ = s.Write([]byte("[redacted]")) }
func (Message) Format(s fmt.State, _ rune)  { _, _ = s.Write([]byte("[redacted]")) }
func (api) Format(s fmt.State, _ rune)      { _, _ = s.Write([]byte("[redacted]")) }

func (Credentials) LogValue() slog.Value { return slog.StringValue("[redacted]") }

func (Identity) LogValue() slog.Value { return slog.StringValue("[redacted]") }

func (Update) LogValue() slog.Value { return slog.StringValue("[redacted]") }

func (Message) LogValue() slog.Value { return slog.StringValue("[redacted]") }

func (api) LogValue() slog.Value { return slog.StringValue("[redacted]") }
