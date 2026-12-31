package s3

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/karma-git/appkit-go/appkit/config"
)

func upload(o *Options) { o.ContentLength = aws.Int64(3); o.ContentType = aws.String("text/plain") }

func mapLookup(env map[string]string) config.LookupFunc {
	return func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
}

func TestEndpoints(t *testing.T) {
	count := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { count++; w.WriteHeader(200) }))
	defer srv.Close()
	c, err := NewClient(t.Context(), Config{Bucket: "files", Region: "us-east-1", Endpoint: srv.URL, PublicEndpoint: "https://files.example.org", AccessKeyID: "example", SecretAccessKey: "example", UsePathStyle: true, PresignTTL: time.Minute, ReadyCheckInterval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err = c.Put(ctx, "key", strings.NewReader("abc")); err != nil {
		t.Fatal(err)
	}
	body, _, err := c.Get(ctx, "key")
	if err != nil {
		t.Fatal(err)
	}
	body.Close()
	if _, err = c.Head(ctx, "key"); err != nil {
		t.Fatal(err)
	}
	if err = c.Delete(ctx, "key"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = c.Ready(ctx); err != nil {
			t.Fatal(err)
		}
	}
	get, err := c.PresignGet(ctx, "key")
	if err != nil {
		t.Fatal(err)
	}
	put, err := c.PresignPut(ctx, "key", upload, func(o *Options) { o.ChecksumSHA256 = aws.String("digest") })
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{get.URL, put.URL} {
		u, err := url.Parse(s)
		if err != nil || u.Host != "files.example.org" || u.Path != "/files/key" {
			t.Fatal("unexpected signed origin or path")
		}
	}
	u, _ := url.Parse(put.URL)
	if u.Query().Get("X-Amz-SignedHeaders") != "content-length;content-type;host;x-amz-checksum-sha256" || count != 5 {
		t.Fatalf("headers=%s server requests=%d", u.Query().Get("X-Amz-SignedHeaders"), count)
	}
}

func TestDualBackendAWSS3Profile(t *testing.T) {
	// Simulate ambient AWS SDK credentials (IRSA / EKS Pod Identity / env) with no static S3_* keys.
	t.Setenv("AWS_ACCESS_KEY_ID", "synthetic-ambient-access-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "synthetic-ambient-aws-secret-key")
	t.Setenv("AWS_SESSION_TOKEN", "synthetic-ambient-session-token")

	env := map[string]string{
		"S3_BUCKET":  "appkit-example-bucket",
		"AWS_REGION": "eu-central-1",
	}
	l := config.NewLoaderWithLookup(mapLookup(env))
	cfg := LoadConfig(l)
	if err := l.Err(); err != nil {
		t.Fatalf("LoadConfig AWS S3: %v", err)
	}
	if cfg.Region != "eu-central-1" || cfg.Endpoint != "" || cfg.PublicEndpoint != "" || cfg.UsePathStyle {
		t.Fatalf("unexpected AWS S3 config: %+v", cfg)
	}
	if cfg.AccessKeyID != "" || cfg.SecretAccessKey != "" {
		t.Fatalf("expected empty static S3 keys for ambient AWS auth, got %q / %q", cfg.AccessKeyID, cfg.SecretAccessKey)
	}

	c, err := NewClient(t.Context(), cfg)
	if err != nil {
		t.Fatalf("NewClient AWS S3: %v", err)
	}
	get, err := c.PresignGet(t.Context(), "invoices/2026/inv-01.pdf")
	if err != nil {
		t.Fatalf("PresignGet: %v", err)
	}
	put, err := c.PresignPut(t.Context(), "invoices/2026/inv-01.pdf", upload)
	if err != nil {
		t.Fatalf("PresignPut: %v", err)
	}

	for _, rawURL := range []string{get.URL, put.URL} {
		u, err := url.Parse(rawURL)
		if err != nil {
			t.Fatalf("parse presigned URL: %v", err)
		}
		if u.Scheme != "https" || u.Host != "appkit-example-bucket.s3.eu-central-1.amazonaws.com" {
			t.Fatalf("expected virtual-hosted AWS S3 origin, got %s://%s", u.Scheme, u.Host)
		}
		if u.Path != "/invoices/2026/inv-01.pdf" {
			t.Fatalf("expected virtual-hosted object path, got %q", u.Path)
		}
		if cred := u.Query().Get("X-Amz-Credential"); !strings.Contains(cred, "/eu-central-1/s3/aws4_request") {
			t.Fatalf("unexpected SigV4 credential scope: %q", cred)
		}
		if u.Query().Get("X-Amz-Security-Token") != "synthetic-ambient-session-token" {
			t.Fatalf("expected ambient session token in presigned query")
		}
	}
}

func TestDualBackendInClusterProfileWithSecretFiles(t *testing.T) {
	dir := t.TempDir()
	akPath := filepath.Join(dir, "access_key_id")
	skPath := filepath.Join(dir, "secret_access_key")
	if err := os.WriteFile(akPath, []byte("synthetic-seaweed-ak\n"), 0o600); err != nil {
		t.Fatalf("write ak: %v", err)
	}
	if err := os.WriteFile(skPath, []byte("synthetic-seaweed-sk\n"), 0o600); err != nil {
		t.Fatalf("write sk: %v", err)
	}

	env := map[string]string{
		"S3_BUCKET":                 "orders-files",
		"S3_REGION":                 "us-east-1",
		"S3_ENDPOINT":               "http://storage.example.org:8333",
		"S3_PUBLIC_ENDPOINT":        "https://files.example.org",
		"S3_USE_PATH_STYLE":         "true",
		"S3_ACCESS_KEY_ID_FILE":     akPath,
		"S3_SECRET_ACCESS_KEY_FILE": skPath,
		"S3_READY_CHECK_INTERVAL":   "0s",
	}
	l := config.NewLoaderWithLookup(mapLookup(env))
	cfg := LoadConfig(l)
	if err := l.Err(); err != nil {
		t.Fatalf("LoadConfig in-cluster: %v", err)
	}
	if cfg.AccessKeyID != "synthetic-seaweed-ak" || cfg.SecretAccessKey != "synthetic-seaweed-sk" {
		t.Fatalf("unexpected file-backed creds: %+v", cfg)
	}
	if !cfg.UsePathStyle || cfg.Endpoint != "http://storage.example.org:8333" || cfg.PublicEndpoint != "https://files.example.org" {
		t.Fatalf("unexpected in-cluster endpoints: %+v", cfg)
	}

	c, err := NewClient(t.Context(), cfg)
	if err != nil {
		t.Fatalf("NewClient in-cluster: %v", err)
	}
	// ReadyCheckInterval == 0 disables live readiness probing.
	if err := c.Ready(t.Context()); err != nil {
		t.Fatalf("expected Ready nil when ReadyCheckInterval==0, got %v", err)
	}
	get, err := c.PresignGet(t.Context(), "exports/report.csv")
	if err != nil {
		t.Fatalf("PresignGet: %v", err)
	}
	u, err := url.Parse(get.URL)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	if u.Host != "files.example.org" || u.Path != "/orders-files/exports/report.csv" {
		t.Fatalf("expected path-style public URL, got %s", get.URL)
	}
}

func TestNewClientValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{
			name: "missing bucket",
			cfg:  Config{Region: "us-east-1"},
		},
		{
			name: "partial static creds (only access key)",
			cfg:  Config{Bucket: "b", Region: "us-east-1", AccessKeyID: "only-ak"},
		},
		{
			name: "partial static creds (only secret key)",
			cfg:  Config{Bucket: "b", Region: "us-east-1", SecretAccessKey: "only-sk"},
		},
		{
			name: "presign ttl too long",
			cfg:  Config{Bucket: "b", Region: "us-east-1", PresignTTL: 8 * 24 * time.Hour},
		},
		{
			name: "negative ready check interval",
			cfg:  Config{Bucket: "b", Region: "us-east-1", ReadyCheckInterval: -time.Second},
		},
		{
			name: "invalid response checksum policy",
			cfg:  Config{Bucket: "b", Region: "us-east-1", PresignTTL: time.Minute, ResponseChecksumValidation: -1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewClient(t.Context(), tc.cfg); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestSeaweedFS(t *testing.T) {
	if os.Getenv("APPKIT_S3_INTEGRATION") == "" {
		t.Skip("set APPKIT_S3_INTEGRATION for a disposable S3 endpoint")
	}
	l := config.NewLoader()
	cfg := LoadConfig(l)
	if err := l.Err(); err != nil {
		t.Fatal(err)
	}
	if cfg.Endpoint == "" || cfg.PublicEndpoint != cfg.Endpoint || cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		t.Fatal("use a disposable endpoint with explicit credentials and matching public origin")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cfg.AutoCreateBucket = true
	c, err := NewClient(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	key := rand.Text()
	put, err := c.PresignPut(ctx, key, upload)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		body, mime string
		ok         bool
	}{{"abc", "text/plain", true}, {"abc", "text/html", false}, {"abcd", "text/plain", false}} {
		req, err := http.NewRequestWithContext(ctx, "PUT", put.URL, strings.NewReader(test.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = put.SignedHeader.Clone()
		req.Header.Set("Content-Type", test.mime)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if (resp.StatusCode == 200) != test.ok || (!test.ok && resp.StatusCode != 403) {
			t.Fatalf("body=%q mime=%s status=%d", test.body, test.mime, resp.StatusCode)
		}
	}
	info, err := c.Head(ctx, key)
	if err != nil || !info.SizeKnown || info.Size != 3 || info.ContentType != "text/plain" {
		t.Fatal(info, err)
	}
	data, info, err := c.GetBounded(ctx, key, 3)
	if err != nil || !info.SizeKnown || info.Size != 3 || string(data) != "abc" {
		t.Fatalf("bounded download mismatch: info %+v, bytes %d, error %v", info, len(data), err)
	}
	get, err := c.PresignGet(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, get.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = get.SignedHeader.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || string(b) != "abc" {
		t.Fatalf("download mismatch: status %d, bytes %d, error %v", resp.StatusCode, len(b), err)
	}
	if err = c.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
}

func TestCanceledGet(t *testing.T) {
	entered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("cancellation did not reach the store")
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, err := NewClient(ctx, Config{Bucket: "files", Region: "us-east-1", Endpoint: srv.URL,
		AccessKeyID: t.Name(), SecretAccessKey: t.Name(), UsePathStyle: true, PresignTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := c.Get(ctx, "key")
		done <- err
	}()
	select {
	case <-entered:
		cancel()
	case <-ctx.Done():
		t.Fatal("GET did not reach the store")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled GET: %v", err)
	}
}
