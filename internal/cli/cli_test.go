package cli

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}

// fakePlatform is the accounts server and admin API, in memory.
type fakePlatform struct {
	mu        sync.Mutex
	themes    map[string]*fakeTheme
	order     []string
	verifier  bool // the code exchange carried a PKCE verifier
	devices   int
	batches   int
	storefont string
}

type fakeTheme struct {
	Theme
	files map[string][]byte
}

func newFake(t *testing.T) (*fakePlatform, *httptest.Server) {
	f := &fakePlatform{themes: map[string]*fakeTheme{}}
	f.add("t-live", "Sahil", "main", nil)
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakePlatform) add(id, name, role string, files map[string][]byte) *fakeTheme {
	if files == nil {
		files = map[string][]byte{}
	}
	th := &fakeTheme{Theme: Theme{ID: id, Name: name, Role: role}, files: files}
	f.themes[id] = th
	f.order = append(f.order, id)
	return th
}

func unzipFiles(b []byte) map[string][]byte {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil
	}
	out := map[string][]byte{}
	for _, zf := range zr.File {
		rc, _ := zf.Open()
		data, _ := io.ReadAll(rc)
		rc.Close()
		out[zf.Name] = data
	}
	return out
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakePlatform) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	if p == "/oauth/token" {
		_ = r.ParseForm()
		if r.Form.Get("grant_type") == "authorization_code" {
			f.verifier = r.Form.Get("code_verifier") != "" && r.Form.Get("code") == "the-code"
		}
		writeJSON(w, map[string]any{"access_token": "at", "refresh_token": "rt", "expires_in": 3600})
		return
	}
	if r.Header.Get("Authorization") != "Bearer at" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	p = strings.TrimPrefix(p, "/admin/v1")
	switch {
	case p == "/me/stores":
		writeJSON(w, map[string]any{"stores": []Store{{ID: "s1", Handle: "demo", Name: "Demo"}}})
		return
	case p == "/me/cli-devices" && r.Method == http.MethodPost:
		f.devices++
		writeJSON(w, map[string]any{"id": "d1"})
		return
	case strings.HasPrefix(p, "/me/cli-devices/"):
		w.WriteHeader(http.StatusNoContent)
		return
	}
	p, ok := strings.CutPrefix(p, "/stores/s1/themes")
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch {
	case p == "" && r.Method == http.MethodGet:
		list := []Theme{}
		for _, id := range f.order {
			if th, ok := f.themes[id]; ok {
				list = append(list, th.Theme)
			}
		}
		writeJSON(w, map[string]any{"data": list})
		return
	case p == "/development" || p == "/upload":
		b, _ := io.ReadAll(r.Body)
		role, name := "development", r.URL.Query().Get("name")
		if p == "/upload" {
			role, name = "unpublished", "Uploaded"
		}
		th := f.add("t"+name, name, role, unzipFiles(b))
		writeJSON(w, th.Theme)
		return
	}
	parts := strings.SplitN(strings.TrimPrefix(p, "/"), "/", 2)
	th := f.themes[parts[0]]
	if th == nil {
		http.NotFound(w, r)
		return
	}
	rest := ""
	if len(parts) > 1 {
		rest = parts[1]
	}
	switch rest {
	case "files":
		var list []remoteFile
		for path, b := range th.files {
			list = append(list, remoteFile{Path: path, Sha: themepkg.Sha(b), Size: len(b)})
		}
		writeJSON(w, map[string]any{"data": list})
	case "files/raw":
		b, ok := th.files[r.URL.Query().Get("path")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	case "files/batch":
		f.batches++
		var in struct {
			Files []batchFile `json:"files"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		var out []map[string]any
		for _, bf := range in.Files {
			switch {
			case bf.Delete:
				delete(th.files, bf.Path)
				out = append(out, map[string]any{"path": bf.Path, "status": "deleted"})
			case bf.Content != nil && strings.Contains(*bf.Content, "{% broken"):
				out = append(out, map[string]any{"path": bf.Path, "status": "failed",
					"errors": []themepkg.Problem{{Path: bf.Path, Line: 1, Severity: "error", Message: "tag not closed"}}})
			case bf.ContentBase64 != nil:
				b, _ := base64.StdEncoding.DecodeString(*bf.ContentBase64)
				th.files[bf.Path] = b
				out = append(out, map[string]any{"path": bf.Path, "status": "saved"})
			default:
				th.files[bf.Path] = []byte(*bf.Content)
				out = append(out, map[string]any{"path": bf.Path, "status": "saved"})
			}
		}
		writeJSON(w, map[string]any{"files": out})
	case "preview":
		writeJSON(w, map[string]any{"url": f.storefont + "/?preview_theme=tok-" + th.ID})
	case "publish":
		for _, o := range f.themes {
			if o.Role == "main" {
				o.Role = "unpublished"
			}
		}
		th.Role = "main"
		writeJSON(w, th.Theme)
	case "":
		if r.Method == http.MethodDelete {
			delete(f.themes, th.ID)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, th.Theme)
	default:
		http.NotFound(w, r)
	}
}

func testEnv(t *testing.T, srv *httptest.Server, signedIn bool) (*Env, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	env := &Env{Out: &out, Err: &out, HC: srv.Client(), EP: Endpoints{API: srv.URL, Accounts: srv.URL},
		Vault: &Vault{Dir: t.TempDir(), Service: "sooquna-test:" + t.Name()}}
	if signedIn {
		if err := env.Vault.Save(Credentials{AccessToken: "at", RefreshToken: "rt", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(env.Vault.Delete)
	return env, &out
}

func run(t *testing.T, env *Env, args ...string) error {
	t.Helper()
	return Run(context.Background(), env, args)
}

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"assets/", "assets/base.css", true},
		{"assets/", "sections/a.liquid", false},
		{"*.css", "assets/base.css", true},
		{"assets/*.css", "assets/base.css", true},
		{"sections/**", "sections/x/y.liquid", true},
		{"**/*.json", "config/settings_data.json", true},
		{"**/*.json", "assets/a.css", false},
		{"templates/**/*.json", "templates/customers/login.json", true},
		{"# comment", "a", false},
		{"", "a", false},
	}
	for _, c := range cases {
		if got := match(c.pattern, c.path); got != c.want {
			t.Errorf("match(%q, %q) = %v", c.pattern, c.path, got)
		}
	}
	f := Filter{Only: []string{"sections/"}, Ignore: []string{"sections/skip.liquid"}}
	if !f.Keep("sections/a.liquid") || f.Keep("sections/skip.liquid") || f.Keep("assets/a.css") {
		t.Error("filter")
	}
}

func TestZipSortedAndReadable(t *testing.T) {
	z, err := Zip(themepkg.Files{"b.liquid": []byte("b"), "a.liquid": []byte("a")})
	if err != nil {
		t.Fatal(err)
	}
	zr, _ := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if len(zr.File) != 2 || zr.File[0].Name != "a.liquid" {
		t.Fatalf("zip order: %v", zr.File)
	}
}

func TestLoginRegistersDevice(t *testing.T) {
	f, srv := newFake(t)
	env, _ := testEnv(t, srv, false)
	env.Open = false
	pr, pw := io.Pipe()
	env.Out = pw
	done := make(chan error, 1)
	go func() { done <- run(t, env, "login"); pw.Close() }()

	sc := bufio.NewScanner(pr)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, srv.URL+"/oauth/authorize?") {
			continue
		}
		u, _ := url.Parse(line)
		q := u.Query()
		if q.Get("client_id") != ClientID || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
			t.Errorf("authorize link: %s", line)
		}
		// A wrong state is refused, and the login doesn't take it.
		resp, err := get(t, q.Get("redirect_uri")+"?code=the-code&state="+url.QueryEscape(q.Get("state")))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		break
	}
	go func() { _, _ = io.Copy(io.Discard, pr) }()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	creds, err := env.Vault.Load()
	if err != nil || creds.AccessToken != "at" || creds.DeviceID != "d1" {
		t.Fatalf("saved credentials: %+v %v", creds, err)
	}
	if !f.verifier || f.devices != 1 {
		t.Fatalf("verifier %v, devices %d", f.verifier, f.devices)
	}

	env.Out = io.Discard
	if err := run(t, env, "logout"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Vault.Load(); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("after logout: %v", err)
	}
}

func TestLoginWrongState(t *testing.T) {
	_, srv := newFake(t)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := Login(context.Background(), srv.Client(), Endpoints{API: srv.URL, Accounts: srv.URL}, false, pw)
		done <- err
		pw.Close()
	}()
	sc := bufio.NewScanner(pr)
	for sc.Scan() {
		if u, err := url.Parse(strings.TrimSpace(sc.Text())); err == nil && u.Query().Get("redirect_uri") != "" {
			resp, err := get(t, u.Query().Get("redirect_uri")+"?code=x&state=forged")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("status %d", resp.StatusCode)
			}
			break
		}
	}
	go func() { _, _ = io.Copy(io.Discard, pr) }()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "state") {
		t.Fatalf("err = %v", err)
	}
}

func TestNotSignedIn(t *testing.T) {
	_, srv := newFake(t)
	env, _ := testEnv(t, srv, false)
	if err := run(t, env, "theme", "list", "--store", "demo"); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("err = %v", err)
	}
}

func TestInitPushPull(t *testing.T) {
	f, srv := newFake(t)
	env, out := testEnv(t, srv, true)
	dir := filepath.Join(t.TempDir(), "mine")

	if err := run(t, env, "theme", "init", dir, "--clone-library", "sahil"); err != nil {
		t.Fatal(err)
	}
	local, err := ReadLocal(dir, Filter{}.WithIgnoreFile(dir))
	if err != nil || len(local) < 20 {
		t.Fatalf("init wrote %d files (%v)", len(local), err)
	}
	if err := run(t, env, "theme", "init", dir); err == nil {
		t.Fatal("init into a non-empty folder")
	}

	// The live theme is guarded.
	if err := run(t, env, "theme", "push", dir, "--store", "demo", "--theme", "live"); err == nil || !strings.Contains(err.Error(), "--allow-live") {
		t.Fatalf("live push: %v", err)
	}

	// A first push sends everything, 50 files a request.
	if err := run(t, env, "theme", "push", dir, "--store", "demo.sooquna.store", "--theme", "Sahil", "--allow-live"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	live := f.themes["t-live"]
	if len(live.files) != len(local) {
		t.Fatalf("pushed %d of %d", len(live.files), len(local))
	}
	if want := (len(local) + 49) / 50; f.batches != want {
		t.Fatalf("batches %d, want %d", f.batches, want)
	}

	// Nothing changed: nothing is sent.
	f.batches = 0
	if err := run(t, env, "theme", "push", dir, "--store", "demo", "--theme", "t-live", "--allow-live"); err != nil {
		t.Fatal(err)
	}
	if f.batches != 0 {
		t.Fatalf("unchanged push sent %d batches", f.batches)
	}

	// One file changed, one removed locally (deleted on the theme), one broken.
	writeFile(t, dir, "assets/extra.css", "body{color:red}")
	_ = os.Remove(filepath.Join(dir, "snippets", firstSnippet(t, dir)))
	writeFile(t, dir, "sections/broken.liquid", "{% broken")
	out.Reset()
	err = run(t, env, "theme", "push", dir, "--store", "demo", "--theme", "t-live", "--allow-live")
	if err == nil || !strings.Contains(out.String(), "✗ sections/broken.liquid:1: tag not closed") {
		t.Fatalf("push with an error: %v\n%s", err, out)
	}
	if string(live.files["assets/extra.css"]) != "body{color:red}" {
		t.Fatal("changed file not pushed")
	}
	if len(live.files) != len(local) { // +extra.css −snippet; broken.liquid failed
		t.Fatalf("theme has %d files, want %d", len(live.files), len(local))
	}
	_ = os.Remove(filepath.Join(dir, "sections/broken.liquid"))

	// --only limits a push; --nodelete keeps theme files.
	live.files["assets/remote-only.css"] = []byte("x")
	writeFile(t, dir, "assets/extra.css", "body{color:blue}")
	if err := run(t, env, "theme", "push", dir, "--store", "demo", "--theme", "t-live", "--allow-live", "--only", "assets/*.css", "--nodelete"); err != nil {
		t.Fatal(err)
	}
	if _, ok := live.files["assets/remote-only.css"]; !ok || string(live.files["assets/extra.css"]) != "body{color:blue}" {
		t.Fatal("--only / --nodelete")
	}

	// Pull brings theme changes down; --clean removes local extras.
	live.files["assets/extra.css"] = []byte("body{color:green}")
	delete(live.files, "assets/remote-only.css")
	writeFile(t, dir, "assets/local-only.css", "y")
	out.Reset()
	if err := run(t, env, "theme", "pull", dir, "--store", "demo", "--clean"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "assets/extra.css")); string(b) != "body{color:green}" {
		t.Fatalf("pull: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "assets/local-only.css")); !os.IsNotExist(err) {
		t.Fatal("--clean kept a local-only file")
	}
	if !strings.Contains(out.String(), "Pulled \"Sahil\": 2 files changed.") {
		t.Fatalf("pull output:\n%s", out)
	}

	// Unpublished upload, publish, share, delete.
	out.Reset()
	if err := run(t, env, "theme", "push", dir, "--store", "demo", "--unpublished"); err != nil {
		t.Fatal(err)
	}
	if th := f.themes["tUploaded"]; th == nil || th.Role != "unpublished" || len(th.files) == 0 {
		t.Fatal("unpublished upload")
	}
	f.storefont = "https://demo.sooquna.store"
	for _, cmd := range []string{"publish", "share", "delete"} {
		if err := run(t, env, "theme", cmd, "--store", "demo", "--theme", "uploaded"); err != nil && cmd != "delete" {
			t.Fatalf("%s: %v", cmd, err)
		}
	}
	if !strings.Contains(out.String(), "https://demo.sooquna.store/?preview_theme=tok-tUploaded") {
		t.Fatalf("share:\n%s", out)
	}
	if err := run(t, env, "theme", "list", "--store", "demo"); err != nil {
		t.Fatal(err)
	}
	if err := run(t, env, "theme", "list", "--store", "other"); err == nil {
		t.Fatal("a store the user can't open")
	}
}

func TestCheckAndPackage(t *testing.T) {
	_, srv := newFake(t)
	env, out := testEnv(t, srv, false)
	dir := filepath.Join(t.TempDir(), "pkg")
	if err := run(t, env, "theme", "init", dir); err != nil {
		t.Fatal(err)
	}
	if err := run(t, env, "theme", "check", dir); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Chdir(t.TempDir())
	if err := run(t, env, "theme", "package", dir); err != nil {
		t.Fatal(err)
	}
	zips, _ := filepath.Glob("*.zip")
	if len(zips) != 1 || !strings.HasPrefix(zips[0], "sahil") {
		t.Fatalf("package: %v", zips)
	}
	b, _ := os.ReadFile(zips[0])
	files := unzipFiles(b)
	if _, ok := files["theme.json"]; !ok {
		t.Fatal("package has no theme.json")
	}
	for p := range files {
		if strings.HasSuffix(p, ".md") || strings.HasPrefix(p, ".") {
			t.Fatalf("package has %s", p)
		}
	}

	writeFile(t, dir, "layout/theme.liquid", "{% if %}")
	if err := run(t, env, "theme", "check", dir); err == nil {
		t.Fatal("check passed a broken layout")
	}
	if err := run(t, env, "theme", "package", dir); err == nil {
		t.Fatal("packaged a broken theme")
	}
}

func TestDevServerReloads(t *testing.T) {
	f, srv := newFake(t)
	var seenCookie, seenQuery string
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("sooquna_preview_theme"); err == nil {
			seenCookie = c.Value
		}
		seenQuery = r.URL.Query().Get("preview_theme")
		if r.URL.Path == "/go" {
			http.Redirect(w, r, "http://"+r.Host+"/cart", http.StatusFound)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "cart", Value: "c1", Domain: "demo.sooquna.store", Secure: true})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "script-src 'self'")
		_, _ = io.WriteString(w, `<html><head><link rel="stylesheet" href="http://`+r.Host+`/assets/base.css"></head><body>hi</body></html>`)
	}))
	defer store.Close()
	f.storefont = store.URL

	env, _ := testEnv(t, srv, true)
	dir := t.TempDir()
	writeFile(t, dir, "assets/base.css", "a{}")
	writeFile(t, dir, "layout/theme.liquid", "{{ content_for_layout }}")
	c := &Client{HC: env.HC, EP: env.EP, Vault: env.Vault}
	if _, err := c.UseStore(context.Background(), "demo"); err != nil {
		t.Fatal(err)
	}
	th, created, err := c.Development(context.Background(), "Development (test)", themepkg.Files{"assets/base.css": []byte("a{}")})
	if err != nil || !created || th.Role != "development" {
		t.Fatalf("development: %+v %v %v", th, created, err)
	}
	if again, created, _ := c.Development(context.Background(), "Development (test)", nil); created || again.ID != th.ID {
		t.Fatal("a second development theme")
	}
	preview, _ := c.Share(context.Background(), th.ID)

	var log syncBuffer
	d := &Dev{C: c, Dir: dir, ThemeID: th.ID, Preview: preview, Addr: "127.0.0.1:0", Out: &log, Interval: 20 * time.Millisecond}
	h, err := d.Handler()
	if err != nil {
		t.Fatal(err)
	}
	local := httptest.NewServer(h)
	defer local.Close()
	d.Addr = strings.TrimPrefix(local.URL, "http://")

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, local.URL+"/", nil)
	req.Header.Set("Accept", "text/html")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	if !strings.Contains(html, "/__sooquna/events") || strings.Index(html, "EventSource") > strings.Index(html, "</body>") {
		t.Fatalf("no reload script before </body>:\n%s", html)
	}
	if !strings.Contains(html, `href="`+local.URL+`/assets/base.css"`) {
		t.Fatalf("storefront links not made local:\n%s", html)
	}
	if seenCookie != "tok-"+th.ID || seenQuery != "tok-"+th.ID {
		t.Fatalf("preview cookie %q, query %q", seenCookie, seenQuery)
	}
	if resp.Header.Get("Content-Security-Policy") != "" {
		t.Fatal("CSP kept (the script would be blocked)")
	}
	if sc := resp.Header.Get("Set-Cookie"); strings.Contains(strings.ToLower(sc), "secure") || strings.Contains(strings.ToLower(sc), "domain") {
		t.Fatalf("cookie: %s", sc)
	}
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	rreq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, local.URL+"/go", nil)
	rr, err := noFollow.Do(rreq)
	if err != nil {
		t.Fatal(err)
	}
	rr.Body.Close()
	if rr.Header.Get("Location") != local.URL+"/cart" {
		t.Fatalf("redirect: %v", rr.Header.Get("Location"))
	}

	// The event stream: a CSS save swaps styles, a Liquid save reloads.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = d.Watch(ctx) }()
	ereq, _ := http.NewRequestWithContext(ctx, http.MethodGet, local.URL+"/__sooquna/events", nil)
	eresp, err := http.DefaultClient.Do(ereq) //nolint:bodyclose // closed below, after the stream is read
	if err != nil {
		t.Fatal(err)
	}
	defer eresp.Body.Close()
	events := make(chan string, 4)
	go func() {
		sc := bufio.NewScanner(eresp.Body)
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				events <- data
			}
		}
	}()
	time.Sleep(60 * time.Millisecond) // the watcher's first look

	wait := func(want string) {
		t.Helper()
		start := time.Now()
		for {
			select {
			case e := <-events:
				// A save can be seen half-written, then whole: a second
				// CSS event for the same save is fine.
				if !strings.Contains(e, `"`+want+`"`) {
					if strings.Contains(e, `"css"`) {
						continue
					}
					t.Fatalf("event %s, want %s", e, want)
				}
				if time.Since(start) > time.Second {
					t.Fatalf("%s took %v", want, time.Since(start))
				}
				return
			case <-time.After(3 * time.Second):
				t.Fatalf("no %s event\n%s", want, log.String())
			}
		}
	}
	writeFile(t, dir, "assets/base.css", "a{color:red}")
	wait("css")
	if got := string(f.themes[th.ID].files["assets/base.css"]); got != "a{color:red}" {
		t.Fatalf("synced css %q", got)
	}
	writeFile(t, dir, "layout/theme.liquid", "<main>{{ content_for_layout }}</main>")
	wait("reload")
	if !strings.Contains(log.String(), "synced in") {
		t.Fatalf("log:\n%s", log.String())
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func get(t *testing.T, u string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(req)
}

func writeFile(t *testing.T, dir, p, s string) {
	t.Helper()
	if err := writeLocal(dir, p, []byte(s)); err != nil {
		t.Fatal(err)
	}
}

func firstSnippet(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "snippets"))
	if err != nil || len(entries) == 0 {
		t.Fatal("no snippets")
	}
	return entries[0].Name()
}

func TestUsageAndUnknown(t *testing.T) {
	_, srv := newFake(t)
	env, out := testEnv(t, srv, false)
	if err := run(t, env); err != nil || !strings.Contains(out.String(), "sooquna theme dev") {
		t.Fatal("usage")
	}
	if err := run(t, env, "version"); err != nil || !strings.Contains(out.String(), "sooquna dev") {
		t.Fatal("version")
	}
	if run(t, env, "nope") == nil || run(t, env, "theme", "nope", "--store", "demo") == nil {
		t.Fatal("unknown commands")
	}
}
