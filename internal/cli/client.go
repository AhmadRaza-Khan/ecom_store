package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Client calls the admin API as the signed-in user, for one store.
type Client struct {
	HC    *http.Client
	EP    Endpoints
	Vault *Vault
	creds *Credentials
	store string // store id
}

// APIError is an error answer from the API.
type APIError struct {
	Status int
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Errors []struct {
		Field   string `json:"field"`
		Message string `json:"message"`
	} `json:"errors"`
}

func (e *APIError) Error() string {
	msg := firstNonEmpty(e.Detail, http.StatusText(e.Status))
	for _, fe := range e.Errors {
		msg += "\n  " + fe.Field + ": " + fe.Message
	}
	return msg
}

func (c *Client) token(ctx context.Context) (string, error) {
	if c.creds == nil {
		creds, err := c.Vault.Load()
		if err != nil {
			return "", err
		}
		c.creds = &creds
	}
	if time.Until(c.creds.ExpiresAt) < time.Minute {
		fresh, err := Refresh(ctx, c.HC, c.EP, *c.creds)
		if err != nil {
			return "", err
		}
		c.creds = &fresh
		if err := c.Vault.Save(fresh); err != nil {
			return "", err
		}
	}
	return c.creds.AccessToken, nil
}

// Do calls path (under /admin/v1) and decodes the answer into out.
func (c *Client) Do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	ctype := ""
	switch b := body.(type) {
	case nil:
	case []byte:
		rd, ctype = bytes.NewReader(b), "application/zip"
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return err
		}
		rd, ctype = bytes.NewReader(raw), "application/json"
	}
	tok, err := c.token(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.EP.API+"/admin/v1"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("User-Agent", "sooquna-cli/"+Version)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := c.HC.Do(req)
	if err != nil {
		return fmt.Errorf("couldn't reach %s: %w", c.EP.API, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 200<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		e := &APIError{Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		if resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("%w (%s)", ErrNotSignedIn, e.Error())
		}
		return e
	}
	switch o := out.(type) {
	case nil:
	case *[]byte:
		*o = raw
	default:
		if len(raw) > 0 {
			return json.Unmarshal(raw, out)
		}
	}
	return nil
}

// Store is a store the user works in.
type Store struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
}

// UseStore picks the store by handle (the user must be its staff or a
// collaborator).
func (c *Client) UseStore(ctx context.Context, handle string) (Store, error) {
	handle = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(handle, ".sooquna.store"), ".sooquna.test"))
	if handle == "" {
		return Store{}, errors.New("give the store: --store your-store (or SOOQUNA_STORE)")
	}
	var r struct {
		Stores []Store `json:"stores"`
	}
	if err := c.Do(ctx, http.MethodGet, "/me/stores?limit=20&q="+url.QueryEscape(handle), nil, &r); err != nil {
		return Store{}, err
	}
	for _, s := range r.Stores {
		if s.Handle == handle {
			c.store = s.ID
			return s, nil
		}
	}
	return Store{}, fmt.Errorf("you don't have access to the store %q", handle)
}

// S is a path in the chosen store.
func (c *Client) S(path string) string { return "/stores/" + c.store + path }

// Seen marks this computer as used (once a day), so the user's list of CLI
// devices stays meaningful.
func (c *Client) Seen(ctx context.Context) {
	if c.creds == nil || c.creds.DeviceID == "" || time.Since(c.creds.SeenAt) < 24*time.Hour {
		return
	}
	if c.Do(ctx, http.MethodPut, "/me/cli-devices/"+c.creds.DeviceID, nil, nil) == nil {
		c.creds.SeenAt = time.Now()
		_ = c.Vault.Save(*c.creds)
	}
}

// RegisterDevice names this computer for the user's list.
func (c *Client) RegisterDevice(ctx context.Context) error {
	name, _ := os.Hostname()
	var d struct {
		ID string `json:"id"`
	}
	if err := c.Do(ctx, http.MethodPost, "/me/cli-devices", map[string]string{"name": firstNonEmpty(name, "Computer")}, &d); err != nil {
		return err
	}
	creds, err := c.Vault.Load()
	if err != nil {
		return err
	}
	creds.DeviceID, creds.SeenAt = d.ID, time.Now()
	c.creds = &creds
	return c.Vault.Save(creds)
}
