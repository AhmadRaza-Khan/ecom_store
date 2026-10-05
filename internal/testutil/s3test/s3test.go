// Package s3test starts one SeaweedFS S3 container per test binary (the same
// server used in local dev) and returns storage configs with fresh buckets.
package s3test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/ecom-platform/ecom/internal/platform/storage"
)

const (
	Image  = "chrislusf/seaweedfs:latest"
	key    = "test-key"
	secret = "test-secret"
)

const s3Config = `{"identities":[{"name":"test","credentials":[{"accessKey":"test-key","secretKey":"test-secret"}],
"actions":["Admin","Read","List","Tagging","Write"]},{"name":"anonymous","actions":["Read"]}]}`

var (
	once     sync.Once
	endpoint string
	startErr error
)

// New returns the shared storage config. Buckets are created once per test
// binary: SeaweedFS allocates volumes per bucket, so a bucket per test would
// exhaust them. Tests are isolated by store id, which prefixes every key.
func New(t testing.TB) storage.Config {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: skipped with -short")
	}
	once.Do(func() { startErr = start() })
	if startErr != nil {
		t.Fatalf("s3test: %v", startErr)
	}
	return cfg
}

var cfg storage.Config

func start() error {
	ctx := context.Background()
	ctr, err := testcontainers.Run(ctx, Image,
		testcontainers.WithCmd("server", "-dir=/data", "-s3", "-s3.port=8333", "-s3.config=/etc/s3.json",
			"-volume.max=100", "-master.volumeSizeLimitMB=128", "-master.volumePreallocate=false"),
		testcontainers.WithFiles(testcontainers.ContainerFile{Reader: strings.NewReader(s3Config), ContainerFilePath: "/etc/s3.json", FileMode: 0o644}),
		testcontainers.WithExposedPorts("8333/tcp"),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("8333/tcp").WithStartupTimeout(90*time.Second)),
	)
	if err != nil {
		return fmt.Errorf("start container: %w", err)
	}
	host, err := ctr.Host(ctx)
	if err != nil {
		return err
	}
	port, err := ctr.MappedPort(ctx, "8333/tcp")
	if err != nil {
		return err
	}
	endpoint = fmt.Sprintf("http://%s:%s", host, port.Port())
	cfg = storage.Config{Endpoint: endpoint, Region: "us-east-1", AccessKeyID: key, SecretKey: secret,
		PublicBucket: "test-public", PrivateBucket: "test-private", PublicBaseURL: endpoint + "/test-public"}
	c := s3.New(s3.Options{Region: cfg.Region, BaseEndpoint: aws.String(endpoint), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(key, secret, "")})
	for _, b := range []string{cfg.PublicBucket, cfg.PrivateBucket} {
		var err error
		for range 40 { // the S3 gateway starts slightly after the port opens
			if _, err = c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(b)}); err == nil {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if err != nil {
			return fmt.Errorf("create bucket %s: %w", b, err)
		}
	}
	return nil
}
