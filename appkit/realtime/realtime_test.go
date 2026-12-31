package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestPublisherPublishBroadcastAndReady(t *testing.T) {
	var gotPath, gotKey string
	var gotBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("X-API-Key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":{}}`))
	}))
	defer srv.Close()

	pub := NewPublisher(Config{
		APIURL: srv.URL,
		APIKey: "secret-key",
	})

	if err := pub.PublishProto(context.Background(), "orders:123", wrapperspb.String("paid")); err != nil {
		t.Fatalf("PublishProto: %v", err)
	}
	if gotPath != "/api/publish" || gotKey != "secret-key" || gotBody["channel"] != "orders:123" {
		t.Fatalf("unexpected publish call: path=%s key=%s body=%+v", gotPath, gotKey, gotBody)
	}

	if err := pub.Broadcast(context.Background(), []string{"ch1", "ch2"}, map[string]string{"k": "v"}); err != nil {
		t.Fatalf("Broadcast: %v", err)
	}
	if gotPath != "/api/broadcast" {
		t.Fatalf("got path %q, want /api/broadcast", gotPath)
	}

	if err := pub.Ready(context.Background()); err != nil {
		t.Fatalf("Ready: %v", err)
	}
	if gotPath != "/api/info" {
		t.Fatalf("got path %q, want /api/info", gotPath)
	}
}

func TestSubscribeProxyHandler(t *testing.T) {
	h := SubscribeProxyHandler(func(_ context.Context, req SubscribeProxyRequest) error {
		if req.User != "u1" {
			return errors.New("forbidden")
		}
		return nil
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/proxy/subscribe", strings.NewReader(`{"user":"u1","channel":"orders:u1"}`))
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"result"`) {
		t.Fatalf("expected allow result, got %s", rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/proxy/subscribe", strings.NewReader(`{"user":"u2","channel":"orders:u1"}`))
	h.ServeHTTP(rec2, req2)
	if !strings.Contains(rec2.Body.String(), `"forbidden"`) {
		t.Fatalf("expected forbidden proxy error, got %s", rec2.Body.String())
	}
}
