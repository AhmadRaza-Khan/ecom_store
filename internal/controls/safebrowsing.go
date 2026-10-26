package controls

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/netsafe"
)

// Google Safe Browsing (specs 34 T7): a domain a merchant connects is looked
// up once; a listed one raises a trust flag for review (never a block: the
// listing may predate the merchant owning the domain).
const safeBrowsingURL = "https://safebrowsing.googleapis.com/v4/threatMatches:find"

// SetSafeBrowsing enables the lookup (GOOGLE_SAFE_BROWSING_KEY). Without a
// key, ScreenDomain does nothing.
func (s *Service) SetSafeBrowsing(key string) {
	s.sbKey = key
	s.sbURL = safeBrowsingURL
	s.sbHTTP = netsafe.New(netsafe.Options{Timeout: 5 * time.Second, NoRedirects: true})
}

// ScreenDomain checks host in the background and flags the store on a match.
func (s *Service) ScreenDomain(ctx context.Context, storeID uuid.UUID, host string) {
	if s.sbKey == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		threats, err := s.safeBrowsing(ctx, host)
		if err != nil {
			s.log.WarnContext(ctx, "safe browsing lookup failed", "host", host, "error", err)
			return
		}
		if len(threats) == 0 {
			return
		}
		if err := s.RaiseFlag(ctx, storeID, "safe_browsing", 80, map[string]any{"hostname": host, "threats": threats}); err != nil {
			s.log.WarnContext(ctx, "raise trust flag", "error", err)
		}
	}()
}

// safeBrowsing returns the threat types listed for the host's pages.
func (s *Service) safeBrowsing(ctx context.Context, host string) ([]string, error) {
	urls := []string{"http://" + host + "/", "https://" + host + "/"}
	entries := make([]map[string]string, 0, len(urls))
	for _, u := range urls {
		entries = append(entries, map[string]string{"url": u})
	}
	body, _ := json.Marshal(map[string]any{
		"client": map[string]string{"clientId": "sooquna", "clientVersion": "1"},
		"threatInfo": map[string]any{
			"threatTypes":      []string{"MALWARE", "SOCIAL_ENGINEERING", "UNWANTED_SOFTWARE", "POTENTIALLY_HARMFUL_APPLICATION"},
			"platformTypes":    []string{"ANY_PLATFORM"},
			"threatEntryTypes": []string{"URL"},
			"threatEntries":    entries,
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.sbURL+"?key="+s.sbKey, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.sbHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("safe browsing: status %d", res.StatusCode)
	}
	var out struct {
		Matches []struct {
			ThreatType string `json:"threatType"`
		} `json:"matches"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out); err != nil {
		return nil, err
	}
	var threats []string
	for _, m := range out.Matches {
		threats = append(threats, m.ThreatType)
	}
	return threats, nil
}
