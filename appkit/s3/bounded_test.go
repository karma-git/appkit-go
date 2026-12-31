package s3

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	awshttp "github.com/aws/smithy-go/transport/http"
)

func testClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	cfg.Bucket, cfg.Region, cfg.UsePathStyle = "files", "us-east-1", true
	cfg.PresignTTL = time.Minute
	cfg.AccessKeyID, cfg.SecretAccessKey = "example", "example"
	c, err := NewClient(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

type observedBody struct {
	io.ReadCloser
	reads, bytes, closes int
	onData               func()
}

func (b *observedBody) Read(p []byte) (int, error) {
	b.reads++
	n, err := b.ReadCloser.Read(p)
	b.bytes += n
	if n > 0 && b.onData != nil {
		b.onData()
	}
	return n, err
}

func (b *observedBody) Close() error {
	b.closes++
	return b.ReadCloser.Close()
}

// Observe one response without changing how the HTTP transport reads it.
func observeResponse(client *http.Client) *observedBody {
	body := new(observedBody)
	transport := client.Transport
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := transport.RoundTrip(r)
		if err == nil {
			body.ReadCloser, resp.Body = resp.Body, body
		}
		return resp, err
	})
	return body
}

func TestObjectSize(t *testing.T) {
	for _, tc := range []struct {
		name   string
		length string
		known  bool
		size   int64
	}{
		{"missing", "", false, 0},
		{"empty", "0", true, 0},
		{"nonempty", "3", true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.length == "" {
					w.(http.Flusher).Flush()
				} else {
					w.Header().Set("Content-Length", tc.length)
				}
				if r.Method == http.MethodGet && tc.length != "0" {
					io.WriteString(w, "abc")
				}
			}))
			defer srv.Close()
			c := testClient(t, Config{Endpoint: srv.URL})
			body, info, err := c.Get(t.Context(), "key")
			if err != nil {
				t.Fatal(err)
			}
			defer body.Close()
			if info.SizeKnown != tc.known || info.Size != tc.size {
				t.Fatalf("Get returned %+v", info)
			}
			head, err := c.Head(t.Context(), "key")
			if err != nil || head.SizeKnown != tc.known || head.Size != tc.size {
				t.Fatalf("Head returned %+v, %v", head, err)
			}
		})
	}
}

func TestGetBounded(t *testing.T) {
	for _, tc := range []struct {
		name, length, payload string
		limit                 int64
		wantErr               error
	}{
		{"chunked", "", "abc", 3, ErrUnknownSize},
		{"empty", "0", "", 0, nil},
		{"exact limit", "3", "abc", 3, nil},
		{"below limit", "3", "abc", math.MaxInt64, nil},
		{"oversize", "1000000000", "", 3, ErrObjectTooLarge},
		{"truncated", "9", "abc", 9, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/other/key" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				w.Header().Set("X-Amz-Meta-Label", "example")
				if tc.length == "" {
					w.(http.Flusher).Flush()
				} else {
					w.Header().Set("Content-Length", tc.length)
				}
				io.WriteString(w, tc.payload)
			}))
			defer srv.Close()
			body := observeResponse(srv.Client())
			c := testClient(t, Config{Endpoint: srv.URL, HTTPClient: srv.Client()})
			got, info, err := c.GetBounded(t.Context(), "key", tc.limit, WithBucket("other"))
			if !errors.Is(err, tc.wantErr) || body.closes != 1 {
				t.Fatalf("error = %v, closes = %d", err, body.closes)
			}
			if err == nil {
				if string(got) != tc.payload || !info.SizeKnown || info.Size != int64(len(got)) || info.Metadata["label"] != "example" {
					t.Fatalf("got %q, %+v", got, info)
				}
			} else if got != nil {
				t.Fatalf("returned partial data %q", got)
			}
			if (err == ErrUnknownSize || err == ErrObjectTooLarge) && body.reads != 0 {
				t.Fatalf("read a rejected body %d times", body.reads)
			}
		})
	}
}

// A custom transport can bypass net/http's Content-Length enforcement.
func TestGetBoundedUntrustedLength(t *testing.T) {
	for _, tc := range []struct {
		name      string
		length    int64
		wantBytes int
		wantErr   error
	}{
		{"negative", -1, 0, ErrUnknownSize},
		{"overflow", math.MaxInt64, 0, ErrObjectTooLarge},
		{"early EOF", 9, 3, io.ErrUnexpectedEOF},
		{"excess data", 1, 2, ErrObjectTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &observedBody{ReadCloser: io.NopCloser(strings.NewReader("abc"))}
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode:    http.StatusOK,
					Header:        http.Header{"Content-Length": {strconv.FormatInt(tc.length, 10)}},
					ContentLength: tc.length,
					Body:          body,
				}, nil
			})
			c := testClient(t, Config{Endpoint: "https://store.invalid", HTTPClient: &http.Client{Transport: transport}})
			got, _, err := c.GetBounded(t.Context(), "key", math.MaxInt64)
			if !errors.Is(err, tc.wantErr) || got != nil || body.bytes != tc.wantBytes || body.closes != 1 {
				t.Fatalf("got %q, error = %v, bytes read = %d, closes = %d", got, err, body.bytes, body.closes)
			}
		})
	}
}

func TestGetBoundedInterrupted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		wantErr error
	}{
		{"cancel during read", 0, context.Canceled},
		{"HTTP client timeout", 250 * time.Millisecond, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "9")
				io.WriteString(w, "abc")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			client := srv.Client()
			client.Timeout = tc.timeout
			body := observeResponse(client)
			if tc.timeout == 0 {
				body.onData = cancel
			}
			c := testClient(t, Config{Endpoint: srv.URL, HTTPClient: client})
			got, _, err := c.GetBounded(ctx, "key", 9)
			if !errors.Is(err, tc.wantErr) || got != nil || body.bytes != 3 || body.closes != 1 {
				t.Fatalf("got %q, error = %v, bytes read = %d, closes = %d", got, err, body.bytes, body.closes)
			}
			if tc.timeout > 0 && ctx.Err() != nil {
				t.Fatal("request outlived HTTP client timeout")
			}
		})
	}
}

func TestRedirectRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirected" {
			t.Error("followed redirect")
			return
		}
		http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	client := srv.Client()
	body := observeResponse(client)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := testClient(t, Config{Endpoint: srv.URL, HTTPClient: client})
	_, _, err := c.GetBounded(t.Context(), "key", 3)
	var resp *awshttp.ResponseError
	if !errors.As(err, &resp) || resp.HTTPStatusCode() != http.StatusTemporaryRedirect || body.closes == 0 {
		t.Fatalf("redirect error = %v, closes = %d", err, body.closes)
	}
}

func TestResponseChecksumValidation(t *testing.T) {
	t.Setenv("AWS_RESPONSE_CHECKSUM_VALIDATION", "WHEN_SUPPORTED")
	for _, tc := range []struct {
		name   string
		policy aws.ResponseChecksumValidation
		header []string
	}{
		{"SDK setting", aws.ResponseChecksumValidationUnset, []string{"ENABLED"}},
		{"strict store", aws.ResponseChecksumValidationWhenRequired, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Values("X-Amz-Checksum-Mode"); !slices.Equal(got, tc.header) {
					t.Errorf("checksum mode = %q, want %q", got, tc.header)
				}
				if tc.header != nil {
					w.Header().Set("X-Amz-Checksum-Crc32", "AAAAAA==")
				}
				io.WriteString(w, "abc")
			}))
			defer srv.Close()
			body := observeResponse(srv.Client())
			c := testClient(t, Config{Endpoint: srv.URL, HTTPClient: srv.Client(), ResponseChecksumValidation: tc.policy})
			got, _, err := c.GetBounded(t.Context(), "key", 3)
			if tc.header == nil {
				if err != nil || string(got) != "abc" {
					t.Fatalf("got %q, %v", got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "checksum") || got != nil {
				t.Fatalf("expected checksum error, got %q, %v", got, err)
			}
			if body.closes != 1 {
				t.Fatalf("closes = %d", body.closes)
			}
		})
	}
}

func TestObjectErrors(t *testing.T) {
	for _, tc := range []struct {
		method, code string
		status       int
	}{
		{http.MethodGet, "AccessDenied", http.StatusForbidden},
		{http.MethodGet, "NoSuchKey", http.StatusNotFound},
		{http.MethodDelete, "AccessDenied", http.StatusForbidden},
	} {
		t.Run(tc.method+"/"+tc.code, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method {
					t.Errorf("unexpected method %s", r.Method)
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, "<Error><Code>"+tc.code+"</Code></Error>")
			}))
			defer srv.Close()
			body := observeResponse(srv.Client())
			c := testClient(t, Config{Endpoint: srv.URL, HTTPClient: srv.Client()})
			var err error
			if tc.method == http.MethodDelete {
				err = c.Delete(t.Context(), "key")
			} else {
				_, _, err = c.GetBounded(t.Context(), "key", 3)
			}
			var resp *awshttp.ResponseError
			if !errors.As(err, &resp) || resp.HTTPStatusCode() != tc.status || body.closes == 0 {
				t.Fatalf("error = %v, closes = %d", err, body.closes)
			}
			var missing *types.NoSuchKey
			if tc.status == http.StatusNotFound && !errors.As(err, &missing) {
				t.Fatalf("expected NoSuchKey, got %v", err)
			}
		})
	}
}

func TestNoImplicitRequests(t *testing.T) {
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected %s request to %s", r.Method, r.URL.Path)
		return nil, nil
	})
	c := testClient(t, Config{Endpoint: "https://store.invalid", HTTPClient: &http.Client{Transport: transport}})
	if err := c.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.GetBounded(t.Context(), "key", -1); err == nil {
		t.Fatal("negative limit accepted")
	}
}
