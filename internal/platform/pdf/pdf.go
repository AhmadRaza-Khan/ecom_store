// Package pdf renders HTML to PDF with Gotenberg (headless Chromium), used for
// purchase orders now and invoices/packing slips later (15, 13).
package pdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
)

var ErrUnavailable = errors.New("pdf: renderer not configured")

type Client struct {
	URL  string // e.g. http://gotenberg:3000
	HTTP *http.Client
}

func New(url string) *Client {
	return &Client{URL: strings.TrimRight(url, "/"), HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// Render converts a self-contained HTML document (inline CSS, no external
// fetches) to an A4 PDF.
func (c *Client) Render(ctx context.Context, html string) ([]byte, error) {
	if c == nil || c.URL == "" {
		return nil, ErrUnavailable
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	f, err := w.CreateFormFile("files", "index.html")
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(f, html); err != nil {
		return nil, err
	}
	for k, v := range map[string]string{"paperWidth": "8.27", "paperHeight": "11.7", "marginTop": "0.4", "marginBottom": "0.4",
		"marginLeft": "0.4", "marginRight": "0.4", "printBackground": "true"} {
		_ = w.WriteField(k, v)
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/forms/chromium/convert/html", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("pdf: %w", err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("pdf: gotenberg %d: %s", resp.StatusCode, bytes.TrimSpace(out[:min(len(out), 300)]))
	}
	return out, nil
}
