package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sooquna/sooquna/internal/platform/buildinfo"
	"github.com/sooquna/sooquna/internal/theme/liquidsyntax"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
	"github.com/sooquna/sooquna/themes"
)

// Version is the build's (stamped into buildinfo at link time, make cli).
var Version = buildinfo.Version

const usage = `sooquna: build Sooquna themes and apps from your computer.

Usage:
  sooquna login                     sign in in your browser
  sooquna logout                    sign out on this computer
  sooquna theme init [dir] [--clone-library sahil]
  sooquna theme dev   [--store s] [--port 9292]
  sooquna theme push  [--store s] [--theme id|name|live] [--unpublished] [--allow-live] [--only glob] [--ignore glob] [--nodelete]
  sooquna theme pull  [--store s] [--theme id|name|live] [--only glob] [--ignore glob] [--clean]
  sooquna theme check [dir]
  sooquna theme package [dir]
  sooquna theme list | publish | delete | share  [--store s] [--theme id|name]
  sooquna app init [dir] [--name "My app"] [--handle my-app]
  sooquna app deploy [dir] [--org id] [--message text] [--release]
  sooquna app versions [dir] [--org id]
  sooquna app release <version> [dir] [--org id]
  sooquna version

The store is --store or SOOQUNA_STORE (its handle). Files the theme doesn't
need are left out, and so is what .sooqunaignore lists. App commands work
in a folder with sooquna.app.toml; the partner organization is --org or
SOOQUNA_ORG (needed only if you're in more than one).
`

// Env is where commands read and write.
type Env struct {
	Out, Err io.Writer
	HC       *http.Client
	EP       Endpoints
	Vault    *Vault
	Open     bool // open the browser for login
}

// DefaultEnv is the real terminal and platform.
func DefaultEnv() *Env {
	ep := DefaultEndpoints()
	cfg, _ := os.UserConfigDir()
	return &Env{Out: os.Stdout, Err: os.Stderr, HC: &http.Client{Timeout: 2 * time.Minute}, EP: ep, Open: true,
		Vault: &Vault{Dir: filepath.Join(cfg, "sooquna"), Service: "sooquna:" + ep.Accounts}}
}

// Run runs a command line; the error is what to print (exit status 1).
func Run(ctx context.Context, env *Env, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(env.Out, usage)
		return nil
	}
	switch args[0] {
	case "version", "--version":
		fmt.Fprintln(env.Out, "sooquna "+Version)
		return nil
	case "login":
		return env.login(ctx)
	case "logout":
		env.Vault.Delete()
		fmt.Fprintln(env.Out, "Signed out on this computer.")
		return nil
	case "theme":
		if len(args) < 2 {
			fmt.Fprint(env.Out, usage)
			return nil
		}
		return env.theme(ctx, args[1], args[2:])
	case "app":
		if len(args) < 2 {
			fmt.Fprint(env.Out, usage)
			return nil
		}
		return env.app(ctx, args[1], args[2:])
	}
	return fmt.Errorf("unknown command %q (sooquna help)", args[0])
}

func (env *Env) login(ctx context.Context) error {
	creds, err := Login(ctx, env.HC, env.EP, env.Open, env.Out)
	if err != nil {
		return err
	}
	if err := env.Vault.Save(creds); err != nil {
		return err
	}
	c := &Client{HC: env.HC, EP: env.EP, Vault: env.Vault}
	if err := c.RegisterDevice(ctx); err != nil {
		return err
	}
	fmt.Fprintln(env.Out, "Signed in. Pick a store with --store or SOOQUNA_STORE.")
	return nil
}

type opts struct {
	store, theme, dir, clone, port       string
	only, ignore                         multi
	unpublished, allowLive, nodelete, cl bool
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func parse(name string, args []string, env *Env) (opts, error) {
	var o opts
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(env.Err)
	fs.StringVar(&o.store, "store", os.Getenv("SOOQUNA_STORE"), "the store's handle")
	fs.StringVar(&o.theme, "theme", "", "a theme's id or name, or live")
	fs.StringVar(&o.dir, "path", ".", "the theme folder")
	fs.StringVar(&o.clone, "clone-library", "sahil", "the library theme to start from")
	fs.StringVar(&o.port, "port", "9292", "dev: the local port")
	fs.Var(&o.only, "only", "only these files (glob, repeatable)")
	fs.Var(&o.ignore, "ignore", "skip these files (glob, repeatable)")
	fs.BoolVar(&o.unpublished, "unpublished", false, "push: as a new unpublished theme")
	fs.BoolVar(&o.allowLive, "allow-live", false, "push: allow changing the live theme")
	fs.BoolVar(&o.nodelete, "nodelete", false, "push: keep theme files missing locally")
	fs.BoolVar(&o.cl, "clean", false, "pull: remove local files the theme doesn't have")
	// A folder may come first or last: theme check ./my-theme
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return o, err
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(pos) > 0 {
		o.dir = pos[0]
	}
	return o, nil
}

func (o opts) filter() Filter {
	return Filter{Only: o.only, Ignore: o.ignore}.WithIgnoreFile(o.dir)
}

func (env *Env) client(ctx context.Context, o opts) (*Client, Store, error) {
	c := &Client{HC: env.HC, EP: env.EP, Vault: env.Vault}
	s, err := c.UseStore(ctx, o.store)
	if err == nil {
		c.Seen(ctx)
	}
	return c, s, err
}

func (env *Env) theme(ctx context.Context, cmd string, args []string) error {
	o, err := parse(cmd, args, env)
	if err != nil {
		return err
	}
	switch cmd {
	case "init":
		return env.initTheme(o)
	case "check":
		return env.check(o)
	case "package":
		return env.pack(o)
	}
	c, store, err := env.client(ctx, o)
	if err != nil {
		return err
	}
	switch cmd {
	case "list":
		list, err := c.Themes(ctx)
		if err != nil {
			return err
		}
		for _, t := range list {
			fmt.Fprintf(env.Out, "%-36s  %-11s  %s\n", t.ID, t.Role, t.Name)
		}
		return nil
	case "push":
		return env.push(ctx, c, o)
	case "pull":
		t, err := c.FindTheme(ctx, firstNonEmpty(o.theme, "live"))
		if err != nil {
			return err
		}
		n, err := c.Pull(ctx, t.ID, o.dir, o.filter(), o.cl, env.Out)
		if err == nil {
			fmt.Fprintf(env.Out, "Pulled %q: %d files changed.\n", t.Name, n)
		}
		return err
	case "publish", "delete", "share":
		if o.theme == "" {
			return errors.New("give the theme: --theme id or name")
		}
		t, err := c.FindTheme(ctx, o.theme)
		if err != nil {
			return err
		}
		switch cmd {
		case "publish":
			if err := c.Publish(ctx, t.ID); err != nil {
				return err
			}
			fmt.Fprintf(env.Out, "%q is live.\n", t.Name)
		case "delete":
			if err := c.DeleteTheme(ctx, t.ID); err != nil {
				return err
			}
			fmt.Fprintf(env.Out, "Deleted %q.\n", t.Name)
		default:
			link, err := c.Share(ctx, t.ID)
			if err != nil {
				return err
			}
			fmt.Fprintln(env.Out, link)
		}
		return nil
	case "dev":
		return env.dev(ctx, c, store, o)
	}
	return fmt.Errorf("unknown command %q (sooquna help)", "theme "+cmd)
}

func (env *Env) push(ctx context.Context, c *Client, o opts) error {
	f := o.filter()
	local, err := ReadLocal(o.dir, f)
	if err != nil {
		return err
	}
	if len(local) == 0 {
		return fmt.Errorf("no theme files in %s", o.dir)
	}
	if o.unpublished {
		t, err := c.CreateUnpublished(ctx, Files(local))
		if err != nil {
			return err
		}
		fmt.Fprintf(env.Out, "Uploaded as %q (%s), unpublished.\n", t.Name, t.ID)
		return nil
	}
	if o.theme == "" {
		return errors.New("give the theme to push to: --theme id or name (or --unpublished for a new one)")
	}
	t, err := c.FindTheme(ctx, o.theme)
	if err != nil {
		return err
	}
	if t.Role == "main" && !o.allowLive {
		return fmt.Errorf("%q is your live theme: add --allow-live to change it", t.Name)
	}
	res, err := c.Push(ctx, t.ID, o.dir, f, !o.nodelete, env.Out)
	if err != nil {
		return err
	}
	fmt.Fprintf(env.Out, "Pushed to %q: %d saved, %d deleted.\n", t.Name, res.Saved, res.Deleted)
	if len(res.Failed) > 0 {
		return fmt.Errorf("%d files have errors and weren't saved", len(res.Failed))
	}
	return nil
}

func (env *Env) check(o opts) error {
	local, err := ReadLocal(o.dir, o.filter())
	if err != nil {
		return err
	}
	probs, bad := Check(Files(local))
	for _, p := range probs {
		fmt.Fprintf(env.Out, "%s%s  %s  %s\n", p.Path, lineOf(p.Line), p.Severity, p.Message)
	}
	if bad {
		return errors.New("the theme has errors")
	}
	fmt.Fprintf(env.Out, "%d files checked: no errors.\n", len(local))
	return nil
}

func (env *Env) pack(o opts) error {
	local, err := ReadLocal(o.dir, o.filter())
	if err != nil {
		return err
	}
	files := Files(local)
	if _, bad := Check(files); bad {
		return errors.New("the theme has errors: run sooquna theme check")
	}
	var m themepkg.Manifest
	_ = jsonUnmarshal(files["theme.json"], &m)
	name := slug(firstNonEmpty(m.Name, filepath.Base(absDir(o.dir)))) + firstNonEmpty(prefixed("-", m.Version), "") + ".zip"
	z, err := Zip(files)
	if err != nil {
		return err
	}
	if err := os.WriteFile(name, z, 0o644); err != nil { //nolint:gosec // a package to upload or share
		return err
	}
	fmt.Fprintf(env.Out, "Packaged %d files into %s.\n", len(files), name)
	return nil
}

// initTheme copies a library theme into a new folder.
func (env *Env) initTheme(o opts) error {
	key := o.clone
	sub, err := fs.Sub(themes.FS, key)
	if err != nil {
		return fmt.Errorf("no library theme %q", key)
	}
	if _, err := fs.Stat(sub, "theme.json"); err != nil {
		return fmt.Errorf("no library theme %q (sahil, sufra, anbar or dukkan)", key)
	}
	dir := o.dir
	if dir == "." {
		dir = key
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s isn't empty", dir)
	}
	n := 0
	err = fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !themepkg.ValidPath(p) {
			return err
		}
		b, err := fs.ReadFile(sub, p)
		if err != nil {
			return err
		}
		n++
		return writeLocal(dir, p, b)
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, ".sooqunaignore"), []byte("# Files to keep out of pushes and packages\n*.md\n"), 0o644); err != nil { //nolint:gosec // part of the project
		return err
	}
	fmt.Fprintf(env.Out, "Created %s from %s (%d files). Next: cd %s && sooquna theme dev --store your-store\n", dir, key, n, dir)
	return nil
}

func (env *Env) dev(ctx context.Context, c *Client, store Store, o opts) error {
	f := o.filter()
	local, err := ReadLocal(o.dir, f)
	if err != nil {
		return err
	}
	if len(local) == 0 {
		return fmt.Errorf("no theme files in %s", o.dir)
	}
	host, _ := os.Hostname()
	t, created, err := c.Development(ctx, "Development ("+firstNonEmpty(host, "computer")+")", Files(local))
	if err != nil {
		return err
	}
	if !created {
		fmt.Fprintln(env.Out, "Syncing your development theme…")
		if _, err := c.Push(ctx, t.ID, o.dir, f, true, env.Out); err != nil {
			return err
		}
	}
	preview, err := c.Share(ctx, t.ID)
	if err != nil {
		return err
	}
	d := &Dev{C: c, Dir: o.dir, Filter: f, ThemeID: t.ID, Preview: preview, Addr: "127.0.0.1:" + o.port, Out: env.Out}
	fmt.Fprintf(env.Out, "\n  Local:   http://%s\n  Preview: %s\n  Editor:  %s/editor/%s/themes/%s/customize\n\nWatching %s for changes (Ctrl+C to stop).\n\n",
		d.Addr, preview, env.EP.admin(), store.Handle, t.ID, absDir(o.dir))
	errc := make(chan error, 1)
	go func() { errc <- d.Serve(ctx) }()
	go func() { _ = d.Watch(ctx) }()
	return <-errc
}

func init() {
	// theme check finds Liquid syntax errors as the platform does.
	if themepkg.LiquidParser == nil {
		themepkg.LiquidParser = liquidsyntax.Check
	}
}
