// Package realtime provides Experimental Centrifugo publishing and subscribe proxy helpers.
package realtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/karma-git/appkit-go/appkit/config"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Config configures the Centrifugo HTTP API client.
type Config struct {
	APIURL         string
	APIKey         string
	Timeout        time.Duration
	HTTPClient     *http.Client
	TracerProvider trace.TracerProvider
}

// LoadConfig loads Centrifugo client configuration from environment variables
// (CENTRIFUGO_API_URL, CENTRIFUGO_API_KEY / CENTRIFUGO_API_KEY_FILE).
func LoadConfig(l *config.Loader) Config {
	return Config{
		APIURL:  strings.TrimRight(l.RequiredString("CENTRIFUGO_API_URL"), "/"),
		APIKey:  l.RequiredSecret("CENTRIFUGO_API_KEY"),
		Timeout: l.Duration("CENTRIFUGO_TIMEOUT", 5*time.Second),
	}
}

// Publisher sends real-time events to Centrifugo so Go services remain stateless.
type Publisher struct {
	apiURL string
	apiKey string
	client *http.Client
	tracer trace.Tracer
}

// NewPublisher creates a Centrifugo HTTP API v1 publisher.
func NewPublisher(cfg Config) *Publisher {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: timeout}
	}
	tp := cfg.TracerProvider
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	return &Publisher{
		apiURL: strings.TrimRight(cfg.APIURL, "/"),
		apiKey: cfg.APIKey,
		client: httpClient,
		tracer: tp.Tracer("appkit/realtime"),
	}
}

func (p *Publisher) Name() string { return "centrifugo" }

// Publish sends a JSON-serializable payload to a single Centrifugo channel.
func (p *Publisher) Publish(ctx context.Context, channel string, data any) error {
	return p.call(ctx, "/api/publish", map[string]any{
		"channel": channel,
		"data":    data,
	}, channel)
}

// PublishProto serializes msg using canonical Protobuf JSON and publishes it to channel.
func (p *Publisher) PublishProto(ctx context.Context, channel string, msg proto.Message) error {
	raw, err := protojson.Marshal(msg)
	if err != nil {
		return fmt.Errorf("realtime: marshal proto: %w", err)
	}
	return p.Publish(ctx, channel, json.RawMessage(raw))
}

// Broadcast sends a payload to multiple Centrifugo channels in one request.
func (p *Publisher) Broadcast(ctx context.Context, channels []string, data any) error {
	return p.call(ctx, "/api/broadcast", map[string]any{
		"channels": channels,
		"data":     data,
	}, strings.Join(channels, ","))
}

// Ready checks connectivity to Centrifugo via /api/info.
func (p *Publisher) Ready(ctx context.Context) error {
	return p.call(ctx, "/api/info", map[string]any{}, "info")
}

type apiResponse struct {
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (p *Publisher) call(ctx context.Context, path string, payload any, channelAttr string) error {
	ctx, span := p.tracer.Start(ctx, "centrifugo"+path,
		trace.WithAttributes(attribute.String("centrifugo.channel", channelAttr)),
	)
	defer span.End()

	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("realtime: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("realtime: create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		req.Header.Set("X-API-Key", p.apiKey)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("realtime: post %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("realtime: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("realtime: %s returned HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	if len(respBody) > 0 {
		var parsed apiResponse
		if err := json.Unmarshal(respBody, &parsed); err == nil && parsed.Error != nil {
			return fmt.Errorf("realtime: centrifugo error %d: %s", parsed.Error.Code, parsed.Error.Message)
		}
	}
	return nil
}

// SubscribeProxyRequest mirrors Centrifugo's HTTP subscribe proxy payload.
type SubscribeProxyRequest struct {
	Client  string `json:"client"`
	User    string `json:"user"`
	Channel string `json:"channel"`
}

// ProxyError is returned in Centrifugo proxy responses to deny a client action.
type ProxyError struct {
	Code    uint32 `json:"code"`
	Message string `json:"message"`
}

// SubscribeProxyHandler adapts a simple Go authorization callback into an http.Handler
// compatible with Centrifugo's HTTP subscribe proxy.
func SubscribeProxyHandler(authorize func(ctx context.Context, req SubscribeProxyRequest) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req SubscribeProxyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := authorize(r.Context(), req); err != nil {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": ProxyError{Code: 103, Message: err.Error()},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{}})
	})
}
