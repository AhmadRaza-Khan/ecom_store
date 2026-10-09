// Package buildinfo holds values stamped at link time:
//
//	go build -ldflags "-X github.com/sooquna/sooquna/internal/platform/buildinfo.Version=v1.2.3 \
//	                   -X github.com/sooquna/sooquna/internal/platform/buildinfo.Commit=abc123"
package buildinfo

var (
	Version = "dev"
	Commit  = "unknown"
)
