// Package storage wraps the S3 API of Cloudflare R2 (SeaweedFS locally).
//
// Buckets: sooquna-assets is public through the CDN (immutable keys, cached
// forever); sooquna-private is reachable only through short-lived signed URLs.
// Tenant objects always live under stores/{store_id}/ (specs 02 §5).
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"
)

var ErrNotFound = errors.New("storage: object not found")

const ImmutableCache = "public, max-age=31536000, immutable"

type Config struct {
	Endpoint      string `env:"S3_ENDPOINT,required"`
	Region        string `env:"S3_REGION" envDefault:"auto"`
	AccessKeyID   string `env:"S3_ACCESS_KEY_ID,required"`
	SecretKey     string `env:"S3_SECRET_ACCESS_KEY,required"`
	PublicBucket  string `env:"S3_BUCKET_PUBLIC" envDefault:"sooquna-assets"`
	PrivateBucket string `env:"S3_BUCKET_PRIVATE" envDefault:"sooquna-private"`
	// PublicBaseURL serves the public bucket (https://cdn.sooquna-cdn.com in
	// production; the S3 endpoint + bucket locally).
	PublicBaseURL string `env:"MEDIA_PUBLIC_BASE_URL,required"`
	// BrowserEndpoint is the S3 endpoint as browsers see it, for presigned
	// uploads (differs from Endpoint when the app reaches storage internally).
	BrowserEndpoint string `env:"S3_BROWSER_ENDPOINT"`
}

type Store struct {
	cfg     Config
	client  *s3.Client
	presign *s3.PresignClient
}

func newClient(cfg Config, endpoint string) *s3.Client {
	return s3.New(s3.Options{
		Region:       cfg.Region,
		BaseEndpoint: aws.String(endpoint),
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretKey, ""),
		UsePathStyle: true, // R2 and SeaweedFS both accept path-style
		// R2/SeaweedFS don't support the newer default integrity checksums.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
}

func New(cfg Config) *Store {
	browser := cfg.BrowserEndpoint
	if browser == "" {
		browser = cfg.Endpoint
	}
	return &Store{cfg: cfg, client: newClient(cfg, cfg.Endpoint), presign: s3.NewPresignClient(newClient(cfg, browser))}
}

func (s *Store) bucket(public bool) string {
	if public {
		return s.cfg.PublicBucket
	}
	return s.cfg.PrivateBucket
}

// StoreKey builds a tenant object key: stores/{store_id}/{parts...}.
func StoreKey(storeID uuid.UUID, parts ...string) string {
	return "stores/" + storeID.String() + "/" + strings.Join(parts, "/")
}

// PublicURL is the CDN URL of a public object.
func (s *Store) PublicURL(key string) string {
	return strings.TrimRight(s.cfg.PublicBaseURL, "/") + "/" + key
}

// PresignPut returns a URL the browser can PUT exactly size bytes of
// contentType to. Both are part of the signature, so they cannot be changed.
func (s *Store) PresignPut(ctx context.Context, public bool, key, contentType string, size int64, ttl time.Duration) (string, http.Header, error) {
	req, err := s.presign.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket(public)), Key: aws.String(key),
		ContentType: aws.String(contentType), ContentLength: aws.Int64(size),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", nil, fmt.Errorf("storage: presign put: %w", err)
	}
	h := http.Header{}
	h.Set("Content-Type", contentType)
	return req.URL, h, nil
}

// PresignGet returns a short-lived download URL (private files, digital goods).
func (s *Store) PresignGet(ctx context.Context, public bool, key, filename string, ttl time.Duration) (string, error) {
	in := &s3.GetObjectInput{Bucket: aws.String(s.bucket(public)), Key: aws.String(key)}
	if filename != "" {
		in.ResponseContentDisposition = aws.String(Attachment(filename))
	}
	req, err := s.presign.PresignGetObject(ctx, in, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", fmt.Errorf("storage: presign get: %w", err)
	}
	return req.URL, nil
}

type ObjectInfo struct {
	Size        int64
	ContentType string
}

func notFound(err error) bool {
	var nf *types.NotFound
	var nk *types.NoSuchKey
	var api smithy.APIError
	return errors.As(err, &nf) || errors.As(err, &nk) || (errors.As(err, &api) && (api.ErrorCode() == "NotFound" || api.ErrorCode() == "NoSuchKey"))
}

func (s *Store) Head(ctx context.Context, public bool, key string) (ObjectInfo, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket(public)), Key: aws.String(key)})
	if err != nil {
		if notFound(err) {
			return ObjectInfo{}, ErrNotFound
		}
		return ObjectInfo{}, fmt.Errorf("storage: head: %w", err)
	}
	return ObjectInfo{Size: aws.ToInt64(out.ContentLength), ContentType: aws.ToString(out.ContentType)}, nil
}

// ReadPrefix returns the first n bytes of an object (magic-byte checks).
func (s *Store) ReadPrefix(ctx context.Context, public bool, key string, n int) ([]byte, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket(public)), Key: aws.String(key), Range: aws.String(fmt.Sprintf("bytes=0-%d", n-1)),
	})
	if err != nil {
		if notFound(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("storage: get range: %w", err)
	}
	defer out.Body.Close()
	return io.ReadAll(io.LimitReader(out.Body, int64(n)))
}

// Get streams an object; the caller closes the reader.
func (s *Store) Get(ctx context.Context, public bool, key string) (io.ReadCloser, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket(public)), Key: aws.String(key)})
	if err != nil {
		if notFound(err) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("storage: get: %w", err)
	}
	return out.Body, nil
}

type PutOptions struct {
	ContentType        string
	CacheControl       string
	ContentDisposition string
}

func (s *Store) Put(ctx context.Context, public bool, key string, body io.ReadSeeker, size int64, o PutOptions) error {
	in := &s3.PutObjectInput{
		Bucket: aws.String(s.bucket(public)), Key: aws.String(key), Body: body,
		ContentLength: aws.Int64(size), ContentType: aws.String(o.ContentType),
	}
	if o.CacheControl != "" {
		in.CacheControl = aws.String(o.CacheControl)
	}
	if o.ContentDisposition != "" {
		in.ContentDisposition = aws.String(o.ContentDisposition)
	}
	if _, err := s.client.PutObject(ctx, in); err != nil {
		return fmt.Errorf("storage: put %s: %w", key, err)
	}
	return nil
}

// Delete removes objects; missing objects are not an error.
func (s *Store) Delete(ctx context.Context, public bool, keys ...string) error {
	for _, k := range keys {
		if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket(public)), Key: aws.String(k)}); err != nil && !notFound(err) {
			return fmt.Errorf("storage: delete %s: %w", k, err)
		}
	}
	return nil
}

// Ping checks the private bucket is reachable (readiness).
func (s *Store) Ping(ctx context.Context) error {
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.cfg.PrivateBucket)})
	return err
}

// Attachment builds a Content-Disposition forcing download, with an RFC 5987
// filename so non-ASCII (Arabic) names survive.
func Attachment(filename string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, filename)
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, urlPathEscape(filename))
}

func urlPathEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// StorePrefixes are every key prefix holding a store's objects (media,
// imports, exports), in both buckets.
func StorePrefixes(storeID uuid.UUID) []string {
	id := storeID.String()
	return []string{"stores/" + id + "/", "exports/" + id + "/", "imports/" + id + "/"}
}

// DeletePrefix removes every object under prefix (store purge, 31); it
// returns how many it deleted.
func (s *Store) DeletePrefix(ctx context.Context, public bool, prefix string) (int, error) {
	if prefix == "" || !strings.HasSuffix(prefix, "/") {
		return 0, errors.New("storage: refusing to delete without a folder prefix")
	}
	n := 0
	p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket(public)), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return n, fmt.Errorf("storage: list %s: %w", prefix, err)
		}
		keys := make([]string, 0, len(page.Contents))
		for _, o := range page.Contents {
			keys = append(keys, aws.ToString(o.Key))
		}
		if len(keys) == 0 {
			continue
		}
		if err := s.Delete(ctx, public, keys...); err != nil {
			return n, err
		}
		n += len(keys)
	}
	return n, nil
}

// CountPrefix counts the objects under prefix (purge verification).
func (s *Store) CountPrefix(ctx context.Context, public bool, prefix string) (int, error) {
	n := 0
	p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket(public)), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return n, fmt.Errorf("storage: list %s: %w", prefix, err)
		}
		n += len(page.Contents)
	}
	return n, nil
}
