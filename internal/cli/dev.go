package cli

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Dev is `sooquna theme dev`: the folder synced to a development theme on
// every save, and a local address showing the store with it, reloading by
// itself (CSS swapped in place, anything else reloads the page).
type Dev struct {
	C        *Client
	Dir      string
	Filter   Filter
	ThemeID  string
	Preview  string // the storefront preview link (?preview_theme=…)
	Addr     string // 127.0.0.1:9292
	Out      io.Writer
	Interval time.Duration // how often files are looked at (default 150ms)

	mu      sync.Mutex
	clients map[chan string]bool
}

// liveScript reloads on changes: CSS links get a fresh query, the rest a
// full reload. It's added to every HTML page the proxy serves.
const liveScript = `<script>(function(){var es=new EventSource("/__sooquna/events");es.onmessage=function(e){var m=JSON.parse(e.data);` +
	`if(m.type==="css"){document.querySelectorAll('link[rel="stylesheet"]').forEach(function(l){var u=new URL(l.href);` +
	`u.searchParams.set("_dev",Date.now());l.href=u.toString();});}else{location.reload();}};})();</script>`

func (d *Dev) broadcast(msg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for ch := range d.clients {
		select {
		case ch <- msg:
		default:
		}
	}
}

func (d *Dev) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	ch := make(chan string, 8)
	d.mu.Lock()
	if d.clients == nil {
		d.clients = map[chan string]bool{}
	}
	d.clients[ch] = true
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.clients, ch)
		d.mu.Unlock()
	}()
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			fmt.Fprintf(w, "data: %s\n\n", msg)
			fl.Flush()
		}
	}
}

// Handler is the local server: the storefront through a proxy (the
// development theme's preview), and the reload stream.
func (d *Dev) Handler() (http.Handler, error) {
	pv, err := url.Parse(d.Preview)
	if err != nil {
		return nil, err
	}
	token := pv.Query().Get("preview_theme")
	target := &url.URL{Scheme: pv.Scheme, Host: pv.Host}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
			pr.Out.Header.Del("Accept-Encoding")                                        // HTML gets the reload script
			pr.Out.AddCookie(&http.Cookie{Name: "sooquna_preview_theme", Value: token}) //nolint:gosec // a request cookie: attributes don't apply
			q := pr.Out.URL.Query()
			if !q.Has("preview_theme") && pr.In.Method == http.MethodGet && acceptsHTML(pr.In) {
				q.Set("preview_theme", token)
				pr.Out.URL.RawQuery = q.Encode()
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			local := "http://" + d.Addr
			if loc := resp.Header.Get("Location"); loc != "" {
				resp.Header.Set("Location", strings.Replace(loc, target.String(), local, 1))
			}
			// Cookies come back to this address (plain http, no domain).
			if cs := resp.Header.Values("Set-Cookie"); len(cs) > 0 {
				resp.Header.Del("Set-Cookie")
				for _, c := range cs {
					c = strings.NewReplacer("; Secure", "", ";Secure", "").Replace(c)
					parts := strings.Split(c, ";")
					kept := parts[:1]
					for _, p := range parts[1:] {
						if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(p)), "domain=") {
							kept = append(kept, p)
						}
					}
					resp.Header.Add("Set-Cookie", strings.Join(kept, ";"))
				}
			}
			if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
				return nil
			}
			body, err := readBody(resp)
			if err != nil {
				return err
			}
			body = bytes.ReplaceAll(body, []byte(target.String()), []byte(local))
			if i := bytes.LastIndex(body, []byte("</body>")); i >= 0 {
				body = append(body[:i], append([]byte(liveScript), body[i:]...)...)
			} else {
				body = append(body, liveScript...)
			}
			resp.Body = io.NopCloser(bytes.NewReader(body))
			resp.ContentLength = int64(len(body))
			resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
			resp.Header.Del("Content-Encoding")
			resp.Header.Set("Cache-Control", "no-store")
			resp.Header.Del("Content-Security-Policy")
			return nil
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__sooquna/events", d.events)
	mux.Handle("/", proxy)
	return mux, nil
}

func acceptsHTML(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/html") || r.Header.Get("Accept") == ""
}

func readBody(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	var rd io.Reader = resp.Body
	if resp.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		rd = gz
	}
	return io.ReadAll(io.LimitReader(rd, 20<<20))
}

type stamp struct {
	mod  time.Time
	size int64
}

// scan is the folder's theme files' modification times.
func (d *Dev) scan() map[string]stamp {
	out := map[string]stamp{}
	_ = filepath.WalkDir(d.Dir, func(full string, e os.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // a file that vanished mid-scan is just not there
		}
		rel, _ := filepath.Rel(d.Dir, full)
		rel = filepath.ToSlash(rel)
		if e.IsDir() {
			if strings.HasPrefix(e.Name(), ".") && rel != "." || e.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !themepkg.ValidPath(rel) || !d.Filter.Keep(rel) {
			return nil
		}
		if info, err := e.Info(); err == nil {
			out[rel] = stamp{info.ModTime(), info.Size()}
		}
		return nil
	})
	return out
}

// Watch syncs saved files until ctx ends: changes go up in one batch, then
// open pages are told (CSS only: styles swap; otherwise: reload).
func (d *Dev) Watch(ctx context.Context) error {
	every := d.Interval
	if every == 0 {
		every = 150 * time.Millisecond
	}
	synced := d.scan() // what the theme has
	last := synced     // the previous look
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		// A change goes up once it looks the same twice in a row: an editor
		// saving (truncate, then write) is never caught half-written.
		now := d.scan()
		var todo []batchFile
		cssOnly := true
		for p, s := range now {
			if old, ok := synced[p]; ok && old == s {
				continue
			}
			if prev, ok := last[p]; !ok || prev != s {
				continue
			}
			b, err := os.ReadFile(filepath.Join(d.Dir, filepath.FromSlash(p))) //nolint:gosec // the developer's theme folder
			if err != nil {
				continue
			}
			todo = append(todo, fileEntry(LocalFile{Path: p, Data: b}))
			cssOnly = cssOnly && isCSS(p)
			synced[p] = s
		}
		for p := range synced {
			_, inNow := now[p]
			_, inLast := last[p]
			if !inNow && !inLast {
				todo = append(todo, batchFile{Path: p, Delete: true})
				cssOnly = false
				delete(synced, p)
			}
		}
		last = now
		if len(todo) == 0 {
			continue
		}
		var res PushResult
		start := time.Now()
		if err := d.C.sendBatches(ctx, d.ThemeID, todo, &res, d.Out); err != nil {
			fmt.Fprintln(d.Out, "  ✗ "+err.Error())
			continue
		}
		if res.Saved+res.Deleted == 0 {
			continue
		}
		kind := "reload"
		if cssOnly {
			kind = "css"
		}
		msg, _ := json.Marshal(map[string]string{"type": kind})
		d.broadcast(string(msg))
		fmt.Fprintf(d.Out, "  synced in %dms\n", time.Since(start).Milliseconds())
	}
}

func isCSS(p string) bool { return strings.HasSuffix(p, ".css") || strings.HasSuffix(p, ".css.liquid") }

// Serve runs the local server until ctx ends.
func (d *Dev) Serve(ctx context.Context) error {
	h, err := d.Handler()
	if err != nil {
		return err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", d.Addr)
	if err != nil {
		return fmt.Errorf("can't listen on %s: %w (try --port)", d.Addr, err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
