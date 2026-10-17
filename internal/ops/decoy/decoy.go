// Package decoy is the public ops tripwire (spec 31 §5): a plausible login
// page for anything hunting the ops console on public 443. It never
// authenticates, has no database or route to ops-api, logs every hit, slows
// credential stuffing with an escalating tarpit, raises alerts and bans.
//
// Isolation is the point: this package imports only the standard library,
// and the process runs with no secrets but its own log, ban list and alert
// webhook URL.
package decoy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Listen        string         // 127.0.0.1:7480 (Caddy proxies ops-looking routes here)
	LogPath       string         // JSON lines of every hit
	BanPath       string         // one IP per line, for fail2ban / nftables
	AlertWebhook  string         // Slack-compatible incoming webhook (optional)
	TrustedProxy  []netip.Prefix // whose X-Forwarded-For is believed (Caddy on loopback)
	ViewBanAfter  int            // page views before a ban (credential posts ban at once)
	TarpitBase    time.Duration
	TarpitMaxStep time.Duration
}

func (c *Config) defaults() {
	if c.ViewBanAfter <= 0 {
		c.ViewBanAfter = 3
	}
	if c.TarpitBase <= 0 {
		c.TarpitBase = time.Second
	}
	if c.TarpitMaxStep <= 0 {
		c.TarpitMaxStep = 8 * time.Second
	}
	if len(c.TrustedProxy) == 0 {
		c.TrustedProxy = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}
	}
}

type Server struct {
	cfg   Config
	log   *slog.Logger
	salt  []byte // per process: password hashes can't be joined across restarts
	http  *http.Client
	mu    sync.Mutex
	hits  map[netip.Addr]*ipState
	files sync.Mutex
}

type ipState struct {
	views   int
	posts   int
	first   time.Time
	banned  bool
	alerted time.Time
}

func New(cfg Config, log *slog.Logger) *Server {
	cfg.defaults()
	salt := make([]byte, 32)
	_, _ = rand.Read(salt)
	return &Server{cfg: cfg, log: log, salt: salt, hits: map[netip.Addr]*ipState{}, http: &http.Client{Timeout: 5 * time.Second}}
}

// Hit is one logged request.
type Hit struct {
	At        time.Time `json:"at"`
	IP        string    `json:"ip"`
	Method    string    `json:"method"`
	Host      string    `json:"host"`
	Path      string    `json:"path"`
	UserAgent string    `json:"user_agent"`
	Username  string    `json:"username,omitempty"`
	// The password may be a real credential reused elsewhere: only a salted
	// hash (per process salt) and its length are kept.
	PasswordHash string `json:"password_sha256,omitempty"`
	PasswordLen  int    `json:"password_len,omitempty"`
	Banned       bool   `json:"banned"`
	DelayMS      int64  `json:"delay_ms,omitempty"`
}

func (s *Server) clientIP(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	remote, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	trusted := false
	for _, p := range s.cfg.TrustedProxy {
		if p.Contains(remote.Unmap()) {
			trusted = true
		}
	}
	if !trusted {
		return remote.Unmap()
	}
	// Caddy appends the client: the last address is the one it saw.
	xff := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	if ip, err := netip.ParseAddr(strings.TrimSpace(xff[len(xff)-1])); err == nil {
		return ip.Unmap()
	}
	return remote.Unmap()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	h := Hit{At: time.Now().UTC(), IP: ip.String(), Method: r.Method, Host: r.Host, Path: truncate(r.URL.Path, 300), UserAgent: truncate(r.UserAgent(), 300)}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'")
	if r.Method != http.MethodPost {
		h.Banned = s.count(ip, false)
		s.record(r.Context(), h, false)
		s.page(w, "")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	_ = r.ParseForm()
	h.Username = truncate(strings.TrimSpace(r.PostForm.Get("email")), 200)
	if pw := r.PostForm.Get("password"); pw != "" {
		sum := sha256.Sum256(append(append([]byte{}, s.salt...), pw...))
		h.PasswordHash, h.PasswordLen = hex.EncodeToString(sum[:]), len([]rune(pw))
	}
	h.Banned = s.count(ip, true)
	delay := s.delay(ip)
	h.DelayMS = delay.Milliseconds()
	s.record(r.Context(), h, true)
	// Tarpit: the goroutine sleeps, no worker is tied up.
	select {
	case <-time.After(delay):
	case <-r.Context().Done():
		return
	}
	s.page(w, "Invalid email or password.")
}

// count tracks the IP and reports whether it is now banned.
func (s *Server) count(ip netip.Addr, post bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.hits[ip]
	if st == nil || time.Since(st.first) > time.Hour && !st.banned {
		st = &ipState{first: time.Now()}
		s.hits[ip] = st
	}
	if post {
		st.posts++
	} else {
		st.views++
	}
	newBan := !st.banned && (st.posts > 0 || st.views >= s.cfg.ViewBanAfter)
	if newBan {
		st.banned = true
		go s.ban(ip)
	}
	return st.banned
}

// delay grows with every attempt from the IP: 1-3 s, then +1 s each, capped.
func (s *Server) delay(ip netip.Addr) time.Duration {
	s.mu.Lock()
	n := 0
	if st := s.hits[ip]; st != nil {
		n = st.posts
	}
	s.mu.Unlock()
	jitter, _ := rand.Int(rand.Reader, big.NewInt(int64(2*time.Second)))
	d := s.cfg.TarpitBase + time.Duration(jitter.Int64()) + time.Duration(max(n-1, 0))*time.Second
	return min(d, s.cfg.TarpitBase+s.cfg.TarpitMaxStep)
}

func (s *Server) appendLine(path string, line []byte) {
	if path == "" {
		return
	}
	s.files.Lock()
	defer s.files.Unlock()
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		s.log.Error("decoy log", "error", err)
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func (s *Server) record(ctx context.Context, h Hit, post bool) {
	line, _ := json.Marshal(h)
	s.appendLine(s.cfg.LogPath, line)
	s.log.WarnContext(ctx, "decoy hit", "ip", h.IP, "method", h.Method, "host", h.Host, "path", h.Path, "security_alert", true)
	s.alert(ctx, h, post)
}

func (s *Server) ban(ip netip.Addr) {
	s.appendLine(s.cfg.BanPath, []byte(ip.String()))
}

// alert posts to the security channel: every credential attempt, and the
// first page view of an IP per 10 minutes.
func (s *Server) alert(ctx context.Context, h Hit, post bool) {
	if s.cfg.AlertWebhook == "" {
		return
	}
	ip, _ := netip.ParseAddr(h.IP)
	s.mu.Lock()
	st := s.hits[ip]
	quiet := st != nil && !post && time.Since(st.alerted) < 10*time.Minute
	if st != nil && !quiet {
		st.alerted = time.Now()
	}
	s.mu.Unlock()
	if quiet {
		return
	}
	what := "visited"
	if post {
		what = "submitted credentials (user " + h.Username + ") to"
	}
	body, _ := json.Marshal(map[string]string{"text": ":rotating_light: Ops decoy: " + h.IP + " " + what + " " + h.Host + h.Path +
		" — UA: " + h.UserAgent + ". Banned: " + boolText(h.Banned) + "."})
	bg := context.WithoutCancel(ctx)
	go func() {
		ctx, cancel := context.WithTimeout(bg, 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.AlertWebhook, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if res, err := s.http.Do(req); err == nil {
			_ = res.Body.Close()
		} else {
			s.log.Error("decoy alert", "error", err)
		}
	}()
}

func boolText(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// The page: plausible and boring. Nothing about the real realm, no scripts.
var loginPage = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow"><title>Sign in · Console</title>
<style>
*{box-sizing:border-box}body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:#f5f5f4;
font:15px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;color:#1c1917}
main{width:100%;max-width:360px;padding:24px}.card{background:#fff;border:1px solid #e7e5e4;border-radius:14px;padding:28px;box-shadow:0 1px 2px rgba(0,0,0,.04)}
h1{font-size:20px;margin:0 0 4px}p.sub{margin:0 0 20px;color:#78716c;font-size:14px}label{display:block;font-size:13px;font-weight:600;margin:14px 0 6px}
input{width:100%;height:40px;border:1px solid #d6d3d1;border-radius:8px;padding:0 12px;font:inherit}
button{margin-top:20px;width:100%;height:40px;border:0;border-radius:8px;background:#1c1917;color:#fff;font:inherit;font-weight:600;cursor:pointer}
.err{margin:0 0 8px;padding:10px 12px;border-radius:8px;background:#fef2f2;color:#991b1b;font-size:14px}
footer{margin-top:16px;text-align:center;color:#a8a29e;font-size:12px}
</style></head><body><main><div class="card"><h1>Sign in</h1><p class="sub">Staff console</p>
{{if .}}<p class="err" role="alert">{{.}}</p>{{end}}
<form method="post" autocomplete="on"><label for="e">Email</label><input id="e" name="email" type="email" required autocomplete="username">
<label for="p">Password</label><input id="p" name="password" type="password" required autocomplete="current-password">
<input type="hidden" name="csrf" value="b7f0c2e19a4d"><button type="submit">Sign in</button></form></div>
<footer>Authorized personnel only. Activity is monitored.</footer></main></body></html>`))

func (s *Server) page(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = loginPage.Execute(w, msg)
}
