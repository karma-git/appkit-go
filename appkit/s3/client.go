// Package s3 connects a service to an S3-compatible bucket. Server requests and
// client-facing signed URLs can use different origins.
//
// Use [Client.GetBounded] for objects that must fit in memory. [Client.Get]
// streams objects of any size, including those with no declared length.
package s3

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	api "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	awshttp "github.com/aws/smithy-go/transport/http"
	"github.com/karma-git/appkit-go/appkit/config"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

type Config struct {
	Bucket, Region, Endpoint, PublicEndpoint, AccessKeyID, SecretAccessKey string
	UsePathStyle, AutoCreateBucket                                         bool
	PresignTTL, ReadyCheckInterval                                         time.Duration
	TracerProvider                                                         trace.TracerProvider
	MeterProvider                                                          metric.MeterProvider

	// HTTPClient supplies the timeout and redirect policy for S3 requests.
	// Leave nil to use the SDK client.
	HTTPClient *http.Client
	// ResponseChecksumValidation overrides the SDK setting when nonzero.
	// Use aws.ResponseChecksumValidationWhenRequired for stores that reject
	// the optional X-Amz-Checksum-Mode header on GetObject.
	ResponseChecksumValidation aws.ResponseChecksumValidation
}

func LoadConfig(l *config.Loader) Config {
	endpoint := l.String("S3_ENDPOINT", "")
	return Config{
		Bucket:             l.RequiredString("S3_BUCKET"),
		Region:             l.String("S3_REGION", l.String("AWS_REGION", "us-east-1")),
		Endpoint:           endpoint,
		PublicEndpoint:     l.String("S3_PUBLIC_ENDPOINT", endpoint),
		AccessKeyID:        l.Secret("S3_ACCESS_KEY_ID", ""),
		SecretAccessKey:    l.Secret("S3_SECRET_ACCESS_KEY", ""),
		UsePathStyle:       l.Bool("S3_USE_PATH_STYLE", false),
		AutoCreateBucket:   l.Bool("S3_AUTO_CREATE_BUCKET", false),
		PresignTTL:         l.Duration("S3_PRESIGN_TTL", 15*time.Minute),
		ReadyCheckInterval: l.Duration("S3_READY_CHECK_INTERVAL", 30*time.Second),
	}
}

type Client struct {
	cfg      Config
	raw      *api.Client
	sign     *api.PresignClient
	mu       sync.Mutex
	checked  time.Time
	probeErr error
}

func NewClient(ctx context.Context, c Config) (*Client, error) {
	if c.Bucket == "" || (c.AccessKeyID == "") != (c.SecretAccessKey == "") || !validTTL(c.PresignTTL) || c.ReadyCheckInterval < 0 {
		return nil, errors.New("invalid S3 configuration: check bucket, credential pair and durations")
	}
	switch c.ResponseChecksumValidation {
	case aws.ResponseChecksumValidationUnset, aws.ResponseChecksumValidationWhenSupported, aws.ResponseChecksumValidationWhenRequired:
	default:
		return nil, errors.New("invalid S3 response checksum policy")
	}
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(c.Region)}
	if c.AccessKeyID != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, "")))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	client := func(endpoint string) *api.Client {
		return api.NewFromConfig(cfg, func(o *api.Options) {
			o.UsePathStyle = c.UsePathStyle
			o.APIOptions = append(o.APIOptions, instrument(c.TracerProvider, c.MeterProvider))
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
			if c.ResponseChecksumValidation != aws.ResponseChecksumValidationUnset {
				o.ResponseChecksumValidation = c.ResponseChecksumValidation
			}
			if c.HTTPClient != nil {
				o.HTTPClient = c.HTTPClient
			}
			if endpoint != "" {
				o.BaseEndpoint = &endpoint
			}
		})
	}
	if c.PublicEndpoint == "" {
		c.PublicEndpoint = c.Endpoint
	}
	return &Client{cfg: c, raw: client(c.Endpoint), sign: api.NewPresignClient(client(c.PublicEndpoint))}, nil
}
func validTTL(d time.Duration) bool { return d >= time.Second && d <= 7*24*time.Hour }
func (*Client) Name() string        { return "s3" }
func (c *Client) Raw() *api.Client  { return c.raw }
func (c *Client) Start(ctx context.Context) error {
	if !c.cfg.AutoCreateBucket {
		return nil
	}
	_, err := c.raw.HeadBucket(ctx, &api.HeadBucketInput{Bucket: &c.cfg.Bucket})
	var resp *awshttp.ResponseError
	if !errors.As(err, &resp) || resp.HTTPStatusCode() != 404 {
		return err
	}
	in := &api.CreateBucketInput{Bucket: &c.cfg.Bucket}
	if c.cfg.Region != "us-east-1" {
		in.CreateBucketConfiguration = &types.CreateBucketConfiguration{LocationConstraint: types.BucketLocationConstraint(c.cfg.Region)}
	}
	_, err = c.raw.CreateBucket(ctx, in)
	return err
}
func (*Client) Stop(context.Context) error { return nil }
func (c *Client) Ready(ctx context.Context) error {
	if c.cfg.ReadyCheckInterval == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.checked) >= c.cfg.ReadyCheckInterval {
		_, c.probeErr = c.raw.HeadBucket(ctx, &api.HeadBucketInput{Bucket: &c.cfg.Bucket})
		c.checked = time.Now()
	}
	return c.probeErr
}

type Options struct {
	Bucket                                                                                     string
	ContentType, CacheControl, ChecksumSHA256, ResponseContentType, ResponseContentDisposition *string
	ContentLength                                                                              *int64
	Metadata                                                                                   map[string]string
	TTL                                                                                        time.Duration
}
type Option func(*Options)

func WithBucket(name string) Option { return func(o *Options) { o.Bucket = name } }
func (c *Client) options(opts []Option) Options {
	o := Options{Bucket: c.cfg.Bucket, TTL: c.cfg.PresignTTL}
	for _, fn := range opts {
		fn(&o)
	}
	return o
}

type ObjectInfo struct {
	// Size is the declared content length in bytes. Check SizeKnown before
	// using Size, since a missing length and an empty object both yield zero.
	Size              int64
	SizeKnown         bool
	ETag, ContentType string
	Metadata          map[string]string
}

func objectInfo(length *int64, etag, contentType *string, metadata map[string]string) ObjectInfo {
	return ObjectInfo{
		Size:        aws.ToInt64(length),
		SizeKnown:   length != nil && *length >= 0,
		ETag:        aws.ToString(etag),
		ContentType: aws.ToString(contentType),
		Metadata:    metadata,
	}
}

func (c *Client) Put(ctx context.Context, key string, body io.Reader, opts ...Option) error {
	o := c.options(opts)
	_, err := c.raw.PutObject(ctx, &api.PutObjectInput{Bucket: &o.Bucket, Key: &key, Body: body, ContentType: o.ContentType, Metadata: o.Metadata, CacheControl: o.CacheControl, ContentLength: o.ContentLength, ChecksumSHA256: o.ChecksumSHA256})
	return err
}

// Get returns a streaming response. The caller must close the body on success.
func (c *Client) Get(ctx context.Context, key string, opts ...Option) (io.ReadCloser, ObjectInfo, error) {
	o := c.options(opts)
	v, err := c.raw.GetObject(ctx, &api.GetObjectInput{Bucket: &o.Bucket, Key: &key})
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	return v.Body, objectInfo(v.ContentLength, v.ETag, v.ContentType, v.Metadata), nil
}

var (
	// ErrUnknownSize means Content-Length was missing or negative.
	ErrUnknownSize = errors.New("s3: unknown object size")
	// ErrObjectTooLarge means the object exceeds the read limit or its declared size.
	ErrObjectTooLarge = errors.New("s3: object too large")
)

// GetBounded reads and closes an object with a known size of at most maxBytes.
// It returns no partial data on error. A short body yields io.ErrUnexpectedEOF.
func (c *Client) GetBounded(ctx context.Context, key string, maxBytes int64, opts ...Option) ([]byte, ObjectInfo, error) {
	if maxBytes < 0 {
		return nil, ObjectInfo{}, errors.New("s3: negative read limit")
	}
	body, info, err := c.Get(ctx, key, opts...)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	defer body.Close()
	if !info.SizeKnown {
		return nil, info, ErrUnknownSize
	}
	if info.Size > maxBytes || info.Size >= math.MaxInt {
		return nil, info, ErrObjectTooLarge
	}

	// Read through EOF for SDK checksum validation. One extra byte detects
	// excess data without trusting the transport to enforce Content-Length.
	data, err := io.ReadAll(io.LimitReader(body, info.Size+1))
	if err != nil {
		return nil, info, err
	}
	if int64(len(data)) < info.Size {
		return nil, info, io.ErrUnexpectedEOF
	}
	if int64(len(data)) > info.Size {
		return nil, info, ErrObjectTooLarge
	}
	return data, info, nil
}

func (c *Client) Head(ctx context.Context, key string, opts ...Option) (ObjectInfo, error) {
	o := c.options(opts)
	v, err := c.raw.HeadObject(ctx, &api.HeadObjectInput{Bucket: &o.Bucket, Key: &key})
	if err != nil {
		return ObjectInfo{}, err
	}
	return objectInfo(v.ContentLength, v.ETag, v.ContentType, v.Metadata), nil
}
func (c *Client) Delete(ctx context.Context, key string, opts ...Option) error {
	o := c.options(opts)
	_, err := c.raw.DeleteObject(ctx, &api.DeleteObjectInput{Bucket: &o.Bucket, Key: &key})
	return err
}
func (c *Client) PresignGet(ctx context.Context, key string, opts ...Option) (*v4.PresignedHTTPRequest, error) {
	o := c.options(opts)
	if !validTTL(o.TTL) {
		return nil, errors.New("invalid presign TTL")
	}
	return c.sign.PresignGetObject(ctx, &api.GetObjectInput{Bucket: &o.Bucket, Key: &key, ResponseContentType: o.ResponseContentType, ResponseContentDisposition: o.ResponseContentDisposition}, func(p *api.PresignOptions) { p.Expires = o.TTL })
}

// putSigner restores the browser upload constraints after the SDK's bodyless
// presign serialization. Never rewrite a URL or headers after signing.
type putSigner struct{ Options }

func (s putSigner) PresignHTTP(ctx context.Context, creds aws.Credentials, r *http.Request, hash, service, region string, t time.Time, fns ...func(*v4.SignerOptions)) (string, http.Header, error) {
	r.Header.Set("Content-Type", *s.ContentType)
	r.ContentLength = *s.ContentLength
	r.Header.Set("Content-Length", strconv.FormatInt(*s.ContentLength, 10))
	if s.ChecksumSHA256 != nil {
		r.Header.Set("X-Amz-Checksum-Sha256", *s.ChecksumSHA256)
	}
	fns = append(fns, func(o *v4.SignerOptions) { o.DisableHeaderHoisting = true })
	return v4.NewSigner().PresignHTTP(ctx, creds, r, hash, service, region, t, fns...)
}
func (c *Client) PresignPut(ctx context.Context, key string, opts ...Option) (*v4.PresignedHTTPRequest, error) {
	o := c.options(opts)
	if !validTTL(o.TTL) || o.ContentType == nil || *o.ContentType == "" || o.ContentLength == nil || *o.ContentLength < 0 {
		return nil, errors.New("presigned PUT requires TTL, content type and exact length")
	}
	return c.sign.PresignPutObject(ctx, &api.PutObjectInput{Bucket: &o.Bucket, Key: &key}, func(p *api.PresignOptions) { p.Expires = o.TTL; p.Presigner = putSigner{o} })
}
