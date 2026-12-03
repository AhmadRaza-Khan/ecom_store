package cli

// sooquna app … (specs-v2/43): scaffold an app's extensions, upload a
// version of it, list versions, release one. The platform runs the
// automated checks on upload.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

const appManifest = "sooquna.app.toml"

type appOpts struct {
	dir, org, message, name, handle string
	release                         bool
	args                            []string
}

func parseApp(name string, args []string, env *Env) (appOpts, error) {
	var o appOpts
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(env.Err)
	fs.StringVar(&o.dir, "path", ".", "the app folder")
	fs.StringVar(&o.org, "org", os.Getenv("SOOQUNA_ORG"), "the partner organization's id")
	fs.StringVar(&o.message, "message", "", "deploy: what's new in this version")
	fs.BoolVar(&o.release, "release", false, "deploy: release the version at once")
	fs.StringVar(&o.name, "name", "", "init: the app's name")
	fs.StringVar(&o.handle, "handle", "", "init: the app's handle (from the partner dashboard)")
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return o, err
		}
		if fs.NArg() == 0 {
			break
		}
		o.args = append(o.args, fs.Arg(0))
		args = fs.Args()[1:]
	}
	return o, nil
}

func (env *Env) app(ctx context.Context, cmd string, args []string) error {
	o, err := parseApp("app "+cmd, args, env)
	if err != nil {
		return err
	}
	switch cmd {
	case "init":
		if len(o.args) > 0 {
			o.dir = o.args[0]
		}
		return env.appInit(o)
	case "deploy":
		if len(o.args) > 0 {
			o.dir = o.args[0]
		}
		return env.appDeploy(ctx, o)
	case "versions":
		if len(o.args) > 0 {
			o.dir = o.args[0]
		}
		return env.appVersions(ctx, o)
	case "release":
		if len(o.args) == 0 {
			return errors.New("give the version: sooquna app release 1.2.0")
		}
		if len(o.args) > 1 {
			o.dir = o.args[1]
		}
		return env.appRelease(ctx, o, o.args[0])
	}
	return fmt.Errorf("unknown command \"app %s\" (sooquna help)", cmd)
}

// ---------- init ----------

const appTomlTemplate = `# The app's manifest (Sooquna app platform). Upload with: sooquna app deploy
name = %q
handle = %q          # the app's handle, as on the partner dashboard
version = "1.0.0"     # raise it for every version you upload
app_url = "https://app.example.com"
redirect_urls = ["https://app.example.com/auth/callback"]
scopes = ["read_products"]
api_version = "2026-10"
embedded = true       # the app's pages open inside the Sooquna admin

[webhooks]
api_version = "2026-10"

  [[webhooks.subscriptions]]
  topics = ["app/uninstalled"]
  uri = "https://app.example.com/webhooks"

  [webhooks.privacy]
  shop_redact_url = "https://app.example.com/webhooks/shop-redact"

# [app_proxy]
# url = "https://app.example.com/proxy"
# subpath = %q       # the store serves it at /apps/<subpath>

# [[admin.links]]
# label = "Settings"
# path = "/settings"
`

const appBlockTemplate = `{%% comment %%} An app block: merchants add it to sections that accept app blocks. {%% endcomment %%}
<div class="%s-rating" {{ block.sooquna_attributes }}>
  <p style="color: {{ block.settings.color }}">{{ block.settings.heading }}</p>
</div>
{{ 'app.css' | asset_url | stylesheet_tag }}

{%% schema %%}
{
  "name": "Star rating",
  "settings": [
    { "type": "text", "id": "heading", "label": "Heading", "default": "Customer reviews" },
    { "type": "color", "id": "color", "label": "Text color", "default": "#111111" }
  ]
}
{%% endschema %%}
`

const appEmbedTemplate = `{%% comment %%} An app embed: on every page while the merchant has it on. {%% endcomment %%}
<script src="{{ 'app.js' | asset_url }}" defer></script>

{%% schema %%}
{
  "name": "%s",
  "target": "body",
  "default_on": false,
  "settings": [
    { "type": "checkbox", "id": "enabled_on_mobile", "label": "Show on phones", "default": true }
  ]
}
{%% endschema %%}
`

func (env *Env) appInit(o appOpts) error {
	name := firstNonEmpty(o.name, "My app")
	handle := firstNonEmpty(o.handle, slug(name))
	if _, err := os.Stat(filepath.Join(o.dir, appManifest)); err == nil {
		return fmt.Errorf("%s already has %s", absDir(o.dir), appManifest)
	}
	files := map[string]string{
		appManifest:                                fmt.Sprintf(appTomlTemplate, name, handle, handle),
		"extensions/theme/blocks/rating.liquid":    fmt.Sprintf(appBlockTemplate, handle),
		"extensions/theme/embeds/widget.liquid":    fmt.Sprintf(appEmbedTemplate, name),
		"extensions/theme/assets/app.css":          "/* Styles for the app's blocks. */\n",
		"extensions/theme/assets/app.js":           "// Runs on every page while the app embed is on.\n",
		"extensions/theme/locales/en.default.json": "{}\n",
	}
	for p, s := range files {
		if err := writeLocal(o.dir, p, []byte(s)); err != nil {
			return err
		}
	}
	fmt.Fprintf(env.Out, "Created an app in %s. Set handle, app_url and scopes in %s, then run sooquna app deploy.\n", absDir(o.dir), appManifest)
	return nil
}

// ---------- deploy, versions, release ----------

// readApp reads the manifest and the bundle's files (the manifest and
// extensions/…; dotfiles left out).
func readApp(dir string) (string, themepkg.Files, error) {
	raw, err := os.ReadFile(filepath.Join(dir, appManifest)) //nolint:gosec // the user's own app folder
	if err != nil {
		return "", nil, fmt.Errorf("no %s in %s (sooquna app init makes one)", appManifest, absDir(dir))
	}
	var m struct {
		Handle  string `toml:"handle"`
		Version string `toml:"version"`
	}
	if err := toml.Unmarshal(raw, &m); err != nil {
		return "", nil, fmt.Errorf("%s: %w", appManifest, err)
	}
	if m.Handle == "" {
		return "", nil, fmt.Errorf("%s: set handle to the app's handle on the partner dashboard", appManifest)
	}
	files := themepkg.Files{appManifest: raw}
	root := filepath.Join(dir, "extensions")
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipDir
			}
			return err
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		b, err := os.ReadFile(p) //nolint:gosec // a file under the user's own app folder
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = b
		return nil
	})
	return m.Handle, files, err
}

type partnerApp struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Handle         string `json:"handle"`
	CurrentVersion string `json:"current_version"`
}

type appVersion struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Status  string `json:"status"`
	Current bool   `json:"current"`
	Message string `json:"message"`
	Stores  int    `json:"stores"`
	Pending int    `json:"pending"`
	Checks  []struct {
		Key    string `json:"key"`
		Status string `json:"status"`
		Detail string `json:"detail"`
	} `json:"checks"`
}

// orgApp finds the partner organization and the app with the handle.
func (env *Env) orgApp(ctx context.Context, c *Client, o appOpts, handle string) (string, partnerApp, error) {
	org := strings.TrimSpace(o.org)
	if org == "" {
		var r struct {
			Organizations []struct {
				ID   string `json:"id"`
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"organizations"`
		}
		if err := c.Do(ctx, http.MethodGet, "/me/organizations", nil, &r); err != nil {
			return "", partnerApp{}, err
		}
		var names []string
		for _, x := range r.Organizations {
			if x.Type == "partner" {
				org = x.ID
				names = append(names, x.Name+" ("+x.ID+")")
			}
		}
		switch len(names) {
		case 0:
			return "", partnerApp{}, errors.New("you're not in a partner organization: join one on the partner dashboard")
		case 1:
		default:
			return "", partnerApp{}, fmt.Errorf("you're in several partner organizations; pick one with --org or SOOQUNA_ORG:\n  %s", strings.Join(names, "\n  "))
		}
	}
	var r struct {
		Data []partnerApp `json:"data"`
	}
	if err := c.Do(ctx, http.MethodGet, "/partners/"+url.PathEscape(org)+"/apps", nil, &r); err != nil {
		return "", partnerApp{}, err
	}
	for _, a := range r.Data {
		if a.Handle == handle {
			return org, a, nil
		}
	}
	return "", partnerApp{}, fmt.Errorf("no app with handle %q in this organization: create it on the partner dashboard, or fix handle in %s", handle, appManifest)
}

func (env *Env) appDeploy(ctx context.Context, o appOpts) error {
	handle, files, err := readApp(o.dir)
	if err != nil {
		return err
	}
	body, err := Zip(files)
	if err != nil {
		return err
	}
	c := &Client{HC: env.HC, EP: env.EP, Vault: env.Vault}
	org, a, err := env.orgApp(ctx, c, o, handle)
	if err != nil {
		return err
	}
	q := url.Values{"message": {o.message}, "release": {fmt.Sprint(o.release)}}
	var v appVersion
	if err := c.Do(ctx, http.MethodPost, "/partners/"+url.PathEscape(org)+"/apps/"+a.ID+"/versions?"+q.Encode(), body, &v); err != nil {
		return err
	}
	for _, ch := range v.Checks {
		if ch.Status == "warn" {
			fmt.Fprintf(env.Out, "warning  %s: %s\n", ch.Key, ch.Detail)
		}
	}
	if v.Status == "released" {
		fmt.Fprintf(env.Out, "Released %s %s: stores that installed it move to it now.\n", a.Name, v.Version)
	} else {
		fmt.Fprintf(env.Out, "Uploaded %s %s. Release it with: sooquna app release %s\n", a.Name, v.Version, v.Version)
	}
	return nil
}

func (env *Env) versions(ctx context.Context, o appOpts) (*Client, string, partnerApp, []appVersion, error) {
	handle, _, err := readApp(o.dir)
	if err != nil {
		return nil, "", partnerApp{}, nil, err
	}
	c := &Client{HC: env.HC, EP: env.EP, Vault: env.Vault}
	org, a, err := env.orgApp(ctx, c, o, handle)
	if err != nil {
		return nil, "", partnerApp{}, nil, err
	}
	var r struct {
		Data []appVersion `json:"data"`
	}
	err = c.Do(ctx, http.MethodGet, "/partners/"+url.PathEscape(org)+"/apps/"+a.ID+"/versions", nil, &r)
	return c, org, a, r.Data, err
}

func (env *Env) appVersions(ctx context.Context, o appOpts) error {
	_, _, a, vs, err := env.versions(ctx, o)
	if err != nil {
		return err
	}
	if len(vs) == 0 {
		fmt.Fprintf(env.Out, "%s has no versions yet: sooquna app deploy uploads one.\n", a.Name)
		return nil
	}
	for _, v := range vs {
		state := v.Status
		if v.Current {
			state = "current"
		}
		fmt.Fprintf(env.Out, "%-10s %-9s %3d stores  %3d waiting  %s\n", v.Version, state, v.Stores, v.Pending, firstLine(v.Message))
	}
	return nil
}

func (env *Env) appRelease(ctx context.Context, o appOpts, version string) error {
	c, org, a, vs, err := env.versions(ctx, o)
	if err != nil {
		return err
	}
	for _, v := range vs {
		if v.Version == strings.TrimPrefix(version, "v") {
			var out appVersion
			if err := c.Do(ctx, http.MethodPost, "/partners/"+url.PathEscape(org)+"/apps/"+a.ID+"/versions/"+v.ID+"/release", map[string]any{}, &out); err != nil {
				return err
			}
			fmt.Fprintf(env.Out, "Released %s %s.\n", a.Name, out.Version)
			return nil
		}
	}
	return fmt.Errorf("%s has no version %s (sooquna app versions)", a.Name, version)
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}
