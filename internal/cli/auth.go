// Package cli is the sooquna command-line tool (specs-v2/47): sign in,
// theme init, pull, push, check, package, dev, and theme management.
package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

// ClientID is the CLI's OAuth client (a public client with PKCE).
const ClientID = "sooquna-cli"

// Endpoints are where the CLI talks to (the platform, or a local one).
type Endpoints struct {
	API      string // https://api.sooquna.com (the admin API is under /admin/v1)
	Accounts string // https://accounts.sooquna.com (sign-in)
}

// DefaultEndpoints are production's, overridden by SOOQUNA_API_URL and
// SOOQUNA_ACCOUNTS_URL (a local platform, staging).
func DefaultEndpoints() Endpoints {
	e := Endpoints{API: "https://api.sooquna.com", Accounts: "https://accounts.sooquna.com"}
	if v := os.Getenv("SOOQUNA_API_URL"); v != "" {
		e.API = strings.TrimRight(v, "/")
	}
	if v := os.Getenv("SOOQUNA_ACCOUNTS_URL"); v != "" {
		e.Accounts = strings.TrimRight(v, "/")
	}
	return e
}

// Credentials are the signed-in user's tokens.
type Credentials struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	DeviceID     string    `json:"device_id,omitempty"`
	SeenAt       time.Time `json:"seen_at,omitempty"` // when the device was last marked used
}

// Vault keeps credentials: the OS keychain (macOS Keychain, Windows
// Credential Manager, the Secret Service on Linux), else a 0600 file in the
// config folder (servers and CI without a keychain).
type Vault struct {
	Dir     string
	Service string // per platform: "sooquna:" + accounts URL
	mu      sync.Mutex
}

func (v *Vault) file() string { return filepath.Join(v.Dir, "credentials.json") }

func (v *Vault) Load() (Credentials, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	var c Credentials
	raw, err := keyring.Get(v.Service, "default")
	if err != nil {
		b, ferr := os.ReadFile(v.file())
		if ferr != nil {
			return c, ErrNotSignedIn
		}
		raw = string(b)
	}
	if json.Unmarshal([]byte(raw), &c) != nil || c.RefreshToken == "" {
		return c, ErrNotSignedIn
	}
	return c, nil
}

func (v *Vault) Save(c Credentials) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	b, _ := json.Marshal(c) //nolint:gosec // the credentials are what the vault stores
	if err := keyring.Set(v.Service, "default", string(b)); err == nil {
		_ = os.Remove(v.file())
		return nil
	}
	if err := os.MkdirAll(v.Dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(v.file(), b, 0o600)
}

func (v *Vault) Delete() {
	v.mu.Lock()
	defer v.mu.Unlock()
	_ = keyring.Delete(v.Service, "default")
	_ = os.Remove(v.file())
}

var ErrNotSignedIn = errors.New("not signed in: run sooquna login")

// tokenResponse is the token endpoint's answer.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	Description  string `json:"error_description"`
}

func (t tokenResponse) credentials(prev Credentials) Credentials {
	c := prev
	c.AccessToken, c.ExpiresAt = t.AccessToken, time.Now().Add(time.Duration(t.ExpiresIn)*time.Second)
	if t.RefreshToken != "" {
		c.RefreshToken = t.RefreshToken
	}
	return c
}

func postToken(ctx context.Context, hc *http.Client, accounts string, form url.Values) (tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, accounts+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("couldn't reach %s: %w", accounts, err)
	}
	defer resp.Body.Close()
	var t tokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&t); err != nil {
		return t, fmt.Errorf("sign-in failed: %s", resp.Status)
	}
	if resp.StatusCode != http.StatusOK || t.AccessToken == "" {
		return t, fmt.Errorf("sign-in failed: %s", firstNonEmpty(t.Description, t.Error, resp.Status))
	}
	return t, nil
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Login runs the browser sign-in: a one-time listener on a loopback port
// receives the authorization code (RFC 8252), exchanged with PKCE.
// openBrowser false prints the link instead.
func Login(ctx context.Context, hc *http.Client, ep Endpoints, openBrowser bool, out io.Writer) (Credentials, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return Credentials{}, err
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)
	verifier, state := randomString(32), randomString(16)
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{"client_id": {ClientID}, "response_type": {"code"}, "redirect_uri": {redirect},
		"scope": {"openid profile email offline_access admin"}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	link := ep.Accounts + "/oauth/authorize?" + q.Encode()

	type result struct {
		code string
		err  error
	}
	got := make(chan result, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		p := r.URL.Query()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch {
		case p.Get("state") != state:
			http.Error(w, "This sign-in link isn't the one the CLI started. Run sooquna login again.", http.StatusBadRequest)
			flush(w)
			got <- result{err: errors.New("sign-in state didn't match")}
		case p.Get("error") != "":
			fmt.Fprint(w, page("Sign-in cancelled", "You can close this tab."))
			flush(w)
			got <- result{err: fmt.Errorf("sign-in: %s", firstNonEmpty(p.Get("error_description"), p.Get("error")))}
		default:
			fmt.Fprint(w, page("Signed in to the Sooquna CLI", "You can close this tab and go back to your terminal."))
			flush(w)
			got <- result{code: p.Get("code")}
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	// The page is sent before the code is handed over; shutting down lets a
	// response still being written finish instead of cutting it off.
	defer func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	fmt.Fprintln(out, "Sign in to Sooquna in your browser:")
	fmt.Fprintln(out, "  "+link)
	if openBrowser {
		_ = open(ctx, link)
	}
	var res result
	select {
	case res = <-got:
	case <-ctx.Done():
		return Credentials{}, ctx.Err()
	case <-time.After(10 * time.Minute):
		return Credentials{}, errors.New("sign-in timed out")
	}
	if res.err != nil {
		return Credentials{}, res.err
	}
	t, err := postToken(ctx, hc, ep.Accounts, url.Values{"grant_type": {"authorization_code"}, "code": {res.code}, "redirect_uri": {redirect},
		"client_id": {ClientID}, "code_verifier": {verifier}})
	if err != nil {
		return Credentials{}, err
	}
	return t.credentials(Credentials{}), nil
}

// Refresh renews the access token.
func Refresh(ctx context.Context, hc *http.Client, ep Endpoints, c Credentials) (Credentials, error) {
	t, err := postToken(ctx, hc, ep.Accounts, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.RefreshToken}, "client_id": {ClientID}})
	if err != nil {
		return c, fmt.Errorf("%w (%w)", ErrNotSignedIn, err)
	}
	return t.credentials(c), nil
}

// flush sends what the handler wrote so far.
func flush(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func page(title, body string) string {
	return `<!doctype html><meta charset="utf-8"><title>` + title + `</title><body style="font-family:system-ui;text-align:center;padding:4rem">` +
		`<h1 style="font-size:1.4rem">` + title + `</h1><p>` + body + `</p></body>`
}

// open shows the sign-in page (link is built from the accounts address and
// URL-encoded parameters, passed as one argument, not through a shell).
//
//nolint:gosec // G204: see above
func open(ctx context.Context, link string) error {
	// The opener hands off to the browser and exits: ending the CLI mustn't kill it.
	ctx = context.WithoutCancel(ctx)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", link)
	case "windows":
		cmd = exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", link)
	default:
		cmd = exec.CommandContext(ctx, "xdg-open", link)
	}
	return cmd.Start()
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
