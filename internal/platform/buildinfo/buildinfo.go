// Package buildinfo holds values stamped at link time:
//
//	go build -ldflags "-X github.com/ecom-platform/ecom/internal/platform/buildinfo.Version=v1.2.3 \
//	                   -X github.com/ecom-platform/ecom/internal/platform/buildinfo.Commit=abc123"
package buildinfo

var (
	Version = "dev"
	Commit  = "unknown"
)
