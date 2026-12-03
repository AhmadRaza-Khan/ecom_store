package theme

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// The visual theme editor (specs 20): one shared draft per theme holds the
// JSON files the editor changed; the storefront renders the theme with the
// draft on top for a design-mode token; Save validates and writes them as
// new file versions.

var (
	ErrNotEditable = errs.Invalid("theme_file_not_editable", "The visual editor only changes JSON templates, section groups and theme settings.")
	ErrNoDraft     = errs.Conflict("theme_no_draft", "There are no unsaved changes.")
	ErrTemplate    = errs.Invalid("invalid_template", "Choose a template type and a name with lowercase letters, numbers, - or _.")
)

// ---------- state ----------

type EditorTemplate struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"` // template | custom_page
	Type   string `json:"type"` // product, collection, … (templates)
	Suffix string `json:"suffix,omitempty"`
	JSON   bool   `json:"json"` // editable with sections
}

type EditorDraft struct {
	Version   int       `json:"version"`
	Files     []string  `json:"files"` // paths with unsaved changes
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
	Stale     bool      `json:"stale"` // the theme changed underneath (code editor, another save)
}

type EditorState struct {
	Theme          Theme                       `json:"theme"`
	Template       string                      `json:"template"`
	Templates      []EditorTemplate            `json:"templates"`
	Groups         []string                    `json:"groups"` // section groups the layout renders, in page order
	Files          map[string]json.RawMessage  `json:"files"`  // the template, its groups and settings_data (draft applied)
	Sections       map[string]*themepkg.Schema `json:"sections"`
	Blocks         map[string]*themepkg.Schema `json:"blocks"`
	SettingsSchema json.RawMessage             `json:"settings_schema"`
	Draft          EditorDraft                 `json:"draft"`
	DesignToken    string                      `json:"design_token"`
	CanEditCode    bool                        `json:"can_edit_code"`
	Locales        []string                    `json:"locales"` // storefront languages the theme has
	// Features: store features on/off (specs 39); sections, blocks and
	// settings groups tagged with a capability that's off are hidden.
	Features map[string]bool `json:"features"`
}

type draftRow struct {
	files       map[string]json.RawMessage
	version     int
	baseVersion int
	by, byID    string
	at          time.Time
}

func loadDraft(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (*draftRow, error) {
	q := `SELECT files, version, base_version, updated_by, updated_by_id, updated_at FROM theme_editor_drafts WHERE theme_id = $1`
	if lock {
		q += " FOR UPDATE"
	}
	var raw []byte
	d := &draftRow{}
	err := tx.QueryRow(ctx, q, id).Scan(&raw, &d.version, &d.baseVersion, &d.by, &d.byID, &d.at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return d, json.Unmarshal(raw, &d.files)
}

// DraftFiles is what the storefront overlays in design mode: the draft's
// files and its version (part of the render cache key).
func (s *Service) DraftFiles(ctx context.Context, tx db.TenantTx, id uuid.UUID) (map[string][]byte, int, error) {
	d, err := loadDraft(ctx, tx, id, false)
	if err != nil || d == nil {
		return nil, 0, err
	}
	out := make(map[string][]byte, len(d.files))
	for p, b := range d.files {
		out[p] = b
	}
	return out, d.version, nil
}

var sectionsTag = regexp.MustCompile(`\{%-?\s*sections\s+['"]([a-z0-9_-]+)['"]`)

func templateList(files themepkg.Files) []EditorTemplate {
	var out []EditorTemplate
	for _, p := range files.Paths() {
		switch {
		case strings.HasPrefix(p, "templates/") && !strings.HasPrefix(p, "templates/customers/") && !strings.HasPrefix(p, "templates/metaobject/") &&
			(strings.HasSuffix(p, ".json") || strings.HasSuffix(p, ".liquid")) && p != "templates/robots.txt.liquid":
			base := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(p, "templates/"), ".json"), ".liquid")
			typ, suffix, _ := strings.Cut(base, ".")
			out = append(out, EditorTemplate{Path: p, Kind: "template", Type: typ, Suffix: suffix, JSON: strings.HasSuffix(p, ".json")})
		case strings.HasPrefix(p, "custom_pages/"):
			out = append(out, EditorTemplate{Path: p, Kind: "custom_page", Type: strings.TrimSuffix(strings.TrimPrefix(p, "custom_pages/"), ".liquid")})
		}
	}
	return out
}

// State is everything the editor needs for one template.
func (s *Service) State(ctx context.Context, id uuid.UUID, template string) (EditorState, error) {
	if err := authz.Require(ctx, authz.ThemesCustomize); err != nil {
		return EditorState{}, err
	}
	var out EditorState
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, false)
		if err != nil {
			return err
		}
		files, err := s.files(ctx, tx, id, false)
		if err != nil {
			return err
		}
		d, err := loadDraft(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if d != nil {
			for p, b := range d.files {
				files[p] = b
			}
			out.Draft = EditorDraft{Version: d.version, UpdatedBy: d.by, UpdatedAt: d.at, Stale: d.baseVersion != t.Version}
			for p := range d.files {
				out.Draft.Files = append(out.Draft.Files, p)
			}
			slices.Sort(out.Draft.Files)
		}
		if out.Draft.Files == nil {
			out.Draft.Files = []string{}
		}
		out.Theme = t
		out.Templates = templateList(files)
		if template == "" {
			template = "templates/index.json"
		}
		if _, ok := files[template]; !ok {
			return ErrFileNotFound
		}
		out.Template = template
		out.Files = map[string]json.RawMessage{}
		if strings.HasSuffix(template, ".json") {
			out.Files[template] = files[template]
		}
		// Section groups in the order the layout renders them.
		seen := map[string]bool{}
		for _, m := range sectionsTag.FindAllSubmatch(files["layout/theme.liquid"], -1) {
			g := string(m[1])
			if !seen[g] && files["sections/"+g+".json"] != nil {
				seen[g] = true
				out.Groups = append(out.Groups, g)
				out.Files["sections/"+g+".json"] = files["sections/"+g+".json"]
			}
		}
		if out.Groups == nil {
			out.Groups = []string{}
		}
		if b := files["config/settings_data.json"]; b != nil {
			out.Files["config/settings_data.json"] = b
		} else {
			out.Files["config/settings_data.json"] = json.RawMessage(`{"current":{}}`)
		}
		out.SettingsSchema = files["config/settings_schema.json"]
		out.Sections, out.Blocks = map[string]*themepkg.Schema{}, map[string]*themepkg.Schema{}
		for _, p := range files.Paths() {
			name := strings.TrimSuffix(p[strings.Index(p, "/")+1:], ".liquid")
			switch {
			case strings.HasPrefix(p, "sections/") && strings.HasSuffix(p, ".liquid"):
				if sch, _ := themepkg.ParseSchema(p, files[p]); sch != nil {
					out.Sections[name] = sch
				}
			case strings.HasPrefix(p, "blocks/"):
				if sch, _ := themepkg.ParseSchema(p, files[p]); sch != nil {
					out.Blocks[name] = sch
				}
			case strings.HasPrefix(p, "locales/") && !strings.HasSuffix(p, ".schema.json"):
				out.Locales = append(out.Locales, strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(p, "locales/"), ".json"), ".default"))
			}
		}
		// Installed apps' blocks, for sections that accept {"type": "@app"}.
		if s.apps != nil {
			layer, err := s.apps(ctx, tx)
			if err != nil {
				return err
			}
			if layer != nil {
				for p, src := range layer.Files {
					if name, ok := strings.CutPrefix(p, "blocks/"); ok && strings.HasPrefix(name, themepkg.AppBlockPrefix) {
						if sch, _ := themepkg.ParseSchema(p, src); sch != nil {
							out.Blocks[strings.TrimSuffix(name, ".liquid")] = sch
						}
					}
				}
			}
		}
		out.CanEditCode = authz.Require(ctx, authz.ThemesEditCode) == nil
		out.Features = map[string]bool{}
		if s.features != nil {
			f, err := s.features(ctx, tx)
			if err != nil {
				return err
			}
			out.Features = f
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	out.DesignToken, err = s.designToken(ctx, id)
	return out, err
}

// ---------- design-mode token ----------

const designTTL = 4 * time.Hour

func designKey(store uuid.UUID, token string) string {
	return cache.ForStore(store).Key("theme_design", token)
}

// designToken lets the storefront render this theme with its draft in design
// mode. It's bound to the theme and user, short-lived, and grants nothing
// in the admin API.
func (s *Service) designToken(ctx context.Context, id uuid.UUID) (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b)
	v, _ := json.Marshal(map[string]string{"theme_id": id.String(), "user_id": audit.ActorFrom(ctx).ID})
	return token, s.rc.Set(ctx, designKey(current(ctx).ID, token), v, designTTL).Err()
}

// ResolveDesign returns the theme a design-mode token is for.
func (s *Service) ResolveDesign(ctx context.Context, store uuid.UUID, token string) (uuid.UUID, bool) {
	if len(token) != 48 {
		return uuid.Nil, false
	}
	raw, err := s.rc.Get(ctx, designKey(store, token)).Bytes()
	if err != nil {
		return uuid.Nil, false
	}
	var v struct {
		ThemeID string `json:"theme_id"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(v.ThemeID)
	return id, err == nil
}

// ---------- draft ops ----------

// Op is one change, JSON-patch style: set (replace or create), add (insert
// into an array, "-" appends), remove, move (from → path). An empty path
// replaces the whole file (undo/redo).
type Op struct {
	Op    string          `json:"op"`
	File  string          `json:"file"`
	Path  string          `json:"path"`
	From  string          `json:"from,omitempty"`
	Value json.RawMessage `json:"value,omitempty"`
}

type DraftInput struct {
	Version int  `json:"version"` // the draft version the editor last saw
	Ops     []Op `json:"ops"`
}

type DraftResult struct {
	Version int                        `json:"version"`
	Files   map[string]json.RawMessage `json:"files"` // the changed files as stored
	Notice  string                     `json:"notice,omitempty"`
}

func jsonPointer(p string) ([]string, error) {
	if p == "" {
		return nil, nil
	}
	if !strings.HasPrefix(p, "/") {
		return nil, fmt.Errorf("path must start with /")
	}
	parts := strings.Split(p[1:], "/")
	for i, s := range parts {
		parts[i] = strings.NewReplacer("~1", "/", "~0", "~").Replace(s)
	}
	return parts, nil
}

// walk returns the container holding the last segment, creating objects on
// the way when create is set.
func walk(doc any, parts []string, create bool) (any, error) {
	cur := doc
	for _, k := range parts[:len(parts)-1] {
		switch c := cur.(type) {
		case map[string]any:
			next, ok := c[k]
			if !ok || next == nil {
				if !create {
					return nil, fmt.Errorf("%q doesn't exist", k)
				}
				next = map[string]any{}
				c[k] = next
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(c) {
				return nil, fmt.Errorf("index %q is out of range", k)
			}
			cur = c[i]
		default:
			return nil, fmt.Errorf("%q isn't an object", k)
		}
	}
	return cur, nil
}

// setAt writes v at parts; insert adds into arrays instead of replacing.
func setAt(doc any, parts []string, v any, insert bool) (any, error) {
	if len(parts) == 0 {
		return v, nil
	}
	parent, err := walk(doc, parts, true)
	if err != nil {
		return nil, err
	}
	last := parts[len(parts)-1]
	switch c := parent.(type) {
	case map[string]any:
		c[last] = v
		return doc, nil
	case []any:
		i := len(c)
		if last != "-" {
			if i, err = strconv.Atoi(last); err != nil || i < 0 || i > len(c) || (!insert && i == len(c)) {
				return nil, fmt.Errorf("index %q is out of range", last)
			}
		}
		if insert || i == len(c) {
			c = slices.Insert(c, i, v)
		} else {
			c[i] = v
		}
		return setAt(doc, parts[:len(parts)-1], c, false)
	}
	return nil, fmt.Errorf("can't set %q here", last)
}

func getAt(doc any, parts []string) (any, error) {
	if len(parts) == 0 {
		return doc, nil
	}
	parent, err := walk(doc, parts, false)
	if err != nil {
		return nil, err
	}
	last := parts[len(parts)-1]
	switch c := parent.(type) {
	case map[string]any:
		v, ok := c[last]
		if !ok {
			return nil, fmt.Errorf("%q doesn't exist", last)
		}
		return v, nil
	case []any:
		i, err := strconv.Atoi(last)
		if err != nil || i < 0 || i >= len(c) {
			return nil, fmt.Errorf("index %q is out of range", last)
		}
		return c[i], nil
	}
	return nil, fmt.Errorf("%q doesn't exist", last)
}

func removeAt(doc any, parts []string) (any, error) {
	if len(parts) == 0 {
		return nil, fmt.Errorf("can't remove a whole file")
	}
	parent, err := walk(doc, parts, false)
	if err != nil {
		return nil, err
	}
	last := parts[len(parts)-1]
	switch c := parent.(type) {
	case map[string]any:
		delete(c, last)
		return doc, nil
	case []any:
		i, err := strconv.Atoi(last)
		if err != nil || i < 0 || i >= len(c) {
			return nil, fmt.Errorf("index %q is out of range", last)
		}
		return setAt(doc, parts[:len(parts)-1], slices.Delete(c, i, i+1), false)
	}
	return nil, fmt.Errorf("%q doesn't exist", last)
}

func applyOp(doc any, op Op) (any, error) {
	parts, err := jsonPointer(op.Path)
	if err != nil {
		return nil, err
	}
	var v any
	if op.Op == "set" || op.Op == "add" {
		if len(op.Value) == 0 {
			return nil, fmt.Errorf("value is missing")
		}
		if err := json.Unmarshal(op.Value, &v); err != nil {
			return nil, fmt.Errorf("value isn't JSON")
		}
	}
	switch op.Op {
	case "set":
		return setAt(doc, parts, v, false)
	case "add":
		return setAt(doc, parts, v, true)
	case "remove":
		return removeAt(doc, parts)
	case "move":
		from, err := jsonPointer(op.From)
		if err != nil || len(from) == 0 {
			return nil, fmt.Errorf("from is invalid")
		}
		moved, err := getAt(doc, from)
		if err != nil {
			return nil, err
		}
		if doc, err = removeAt(doc, from); err != nil {
			return nil, err
		}
		return setAt(doc, parts, moved, true)
	}
	return nil, fmt.Errorf("unknown op %q", op.Op)
}

// codeSettings collects html/liquid setting values in a document (only
// people who may edit code may change them: they run arbitrary markup).
func codeSettings(files themepkg.Files, p string, doc []byte) map[string]string {
	out := map[string]string{}
	t, _ := themepkg.ParseTemplate(p, doc)
	if t == nil {
		return out
	}
	schemaOf := func(path string) *themepkg.Schema { s, _ := themepkg.ParseSchema(path, files[path]); return s }
	var blocks func(prefix string, parent *themepkg.Schema, bs map[string]themepkg.BlockData)
	collect := func(prefix string, defs []themepkg.Setting, vals map[string]any) {
		for _, d := range defs {
			if d.Type == "html" || d.Type == "liquid" {
				raw, _ := json.Marshal(vals[d.ID])
				out[prefix+"/"+d.ID] = string(raw)
			}
		}
	}
	blocks = func(prefix string, parent *themepkg.Schema, bs map[string]themepkg.BlockData) {
		for id, b := range bs {
			var defs []themepkg.Setting
			var child *themepkg.Schema
			if parent != nil {
				for _, bd := range parent.Blocks {
					if bd.Type == b.Type {
						defs = bd.Settings
					}
				}
			}
			if len(defs) == 0 && files["blocks/"+b.Type+".liquid"] != nil {
				child = schemaOf("blocks/" + b.Type + ".liquid")
				if child != nil {
					defs = child.Settings
				}
			}
			collect(prefix+"/"+id, defs, b.Settings)
			blocks(prefix+"/"+id, child, b.Blocks)
		}
	}
	for id, sd := range t.Sections {
		sch := schemaOf("sections/" + sd.Type + ".liquid")
		if sch == nil {
			continue
		}
		collect(id, sch.Settings, sd.Settings)
		blocks(id, sch, sd.Blocks)
	}
	return out
}

// ApplyDraft applies editor ops to the shared draft. Every touched file is
// checked (structure and setting values); a failing op changes nothing.
func (s *Service) ApplyDraft(ctx context.Context, id uuid.UUID, in DraftInput) (DraftResult, error) {
	if err := authz.Require(ctx, authz.ThemesCustomize); err != nil {
		return DraftResult{}, err
	}
	if len(in.Ops) == 0 || len(in.Ops) > 200 {
		return DraftResult{}, errs.Invalid("invalid_ops", "Send between 1 and 200 changes.")
	}
	canCode := authz.Require(ctx, authz.ThemesEditCode) == nil
	actor := audit.ActorFrom(ctx)
	out := DraftResult{Files: map[string]json.RawMessage{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := getTheme(ctx, tx, id, false)
		if err != nil {
			return err
		}
		d, err := loadDraft(ctx, tx, id, true)
		if err != nil {
			return err
		}
		files, err := s.files(ctx, tx, id, false)
		if err != nil {
			return err
		}
		base := themepkg.Files{}
		for p, b := range files {
			base[p] = b
		}
		draft := map[string]json.RawMessage{}
		version, baseVersion := 0, t.Version
		if d != nil {
			draft, version, baseVersion = d.files, d.version, d.baseVersion
			for p, b := range d.files {
				files[p] = b
			}
			if in.Version != d.version && d.byID != actor.ID && d.byID != "" {
				out.Notice = fmt.Sprintf("%s also changed this theme. Their changes are kept where you didn't edit the same setting.", d.by)
			}
		}
		docs := map[string]any{}
		for i, op := range in.Ops {
			if !themepkg.IsEditorFile(op.File) {
				return ErrNotEditable
			}
			doc, ok := docs[op.File]
			if !ok {
				src, exists := files[op.File]
				if !exists && op.Path != "" {
					return ErrFileNotFound
				}
				if exists && json.Unmarshal(src, &doc) != nil {
					return errs.Invalid("invalid_json", op.File+" isn't valid JSON.")
				}
			}
			if doc, err = applyOp(doc, op); err != nil {
				return errs.Invalid("invalid_op", fmt.Sprintf("Change %d (%s %s%s): %s", i+1, op.Op, op.File, op.Path, err.Error()))
			}
			docs[op.File] = doc
		}
		for p, doc := range docs {
			b, err := json.Marshal(doc)
			if err != nil {
				return err
			}
			files[p] = b
			probs := themepkg.Errors(append(themepkg.CheckFile(files, p), themepkg.CheckValues(files, p)...))
			if len(probs) > 0 {
				return InvalidTheme(probs)
			}
			if !canCode && !mapsEqual(codeSettings(files, p, b), codeSettings(files, p, base[p])) {
				return errs.Forbidden("forbidden", "Changing HTML and Liquid settings needs code editing permission.")
			}
			if bytes.Equal(b, compactJSON(base[p])) {
				delete(draft, p) // back to the saved file
			} else {
				draft[p] = b
			}
			out.Files[p] = b
		}
		raw, _ := json.Marshal(draft)
		out.Version = version + 1
		_, err = tx.Exec(ctx, `INSERT INTO theme_editor_drafts (store_id, theme_id, files, base_version, version, updated_by, updated_by_id, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, now())
			ON CONFLICT (store_id, theme_id) DO UPDATE SET files = excluded.files, version = excluded.version,
			  updated_by = excluded.updated_by, updated_by_id = excluded.updated_by_id, updated_at = now()`,
			tx.StoreID(), id, raw, baseVersion, out.Version, actor.Name, actor.ID)
		return err
	})
	if err == nil {
		s.publish(ctx, current(ctx).ID, "theme.draft_changed", map[string]any{"theme_id": id, "version": out.Version, "by_id": actor.ID, "by": actor.Name})
	}
	return out, err
}

func compactJSON(b []byte) []byte {
	if b == nil {
		return nil
	}
	var v any
	if json.Unmarshal(b, &v) != nil {
		return b
	}
	out, _ := json.Marshal(v)
	return out
}

// mapsEqual compares setting values, treating unset (null) as absent.
func mapsEqual(a, b map[string]string) bool {
	set := func(m map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range m {
			if v != "null" {
				out[k] = v
			}
		}
		return out
	}
	x, y := set(a), set(b)
	if len(x) != len(y) {
		return false
	}
	for k, v := range x {
		if y[k] != v {
			return false
		}
	}
	return true
}

// SaveDraft writes the draft's files as new versions (one change), after
// checking every file again against the current theme.
func (s *Service) SaveDraft(ctx context.Context, id uuid.UUID) ([]string, error) {
	if err := authz.Require(ctx, authz.ThemesCustomize); err != nil {
		return nil, err
	}
	var saved []string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, true); err != nil {
			return err
		}
		d, err := loadDraft(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if d == nil || len(d.files) == 0 {
			return ErrNoDraft
		}
		files, err := s.files(ctx, tx, id, false)
		if err != nil {
			return err
		}
		for p, b := range d.files {
			files[p] = b
		}
		var probs []themepkg.Problem
		for p := range d.files {
			probs = append(probs, themepkg.Errors(append(themepkg.CheckFile(files, p), themepkg.CheckValues(files, p)...))...)
		}
		if len(probs) > 0 {
			return InvalidTheme(probs)
		}
		for p := range d.files {
			saved = append(saved, p)
		}
		slices.Sort(saved)
		for _, p := range saved {
			pretty := &bytes.Buffer{}
			if json.Indent(pretty, d.files[p], "", "  ") != nil {
				pretty = bytes.NewBuffer(d.files[p])
			}
			pretty.WriteByte('\n')
			if err := s.putRaw(ctx, tx, id, p, pretty.Bytes()); err != nil {
				return err
			}
			if err := setProblems(ctx, tx, id, p, nil); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM theme_editor_drafts WHERE theme_id = $1`, id); err != nil {
			return err
		}
		return s.changed(ctx, tx, id, "theme.customized", map[string]any{"files": saved})
	})
	s.announce(ctx, err, id, "theme.customized", map[string]any{"files": saved})
	if err == nil {
		s.publish(ctx, current(ctx).ID, "theme.draft_changed", map[string]any{"theme_id": id, "version": 0, "saved": true, "by_id": audit.ActorFrom(ctx).ID})
	}
	return saved, err
}

// DiscardDraft drops the unsaved changes.
func (s *Service) DiscardDraft(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.ThemesCustomize); err != nil {
		return err
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM theme_editor_drafts WHERE theme_id = $1`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.draft_discarded", ResourceType: "theme", ResourceID: id.String()})
	})
	if err == nil {
		s.publish(ctx, current(ctx).ID, "theme.draft_changed", map[string]any{"theme_id": id, "version": 0, "discarded": true, "by_id": audit.ActorFrom(ctx).ID})
	}
	return err
}

// ---------- templates ----------

var templateTypes = map[string]bool{"product": true, "collection": true, "page": true, "blog": true, "article": true, "index": true,
	"cart": true, "search": true, "list-collections": true, "404": true, "password": true}
var suffixRe = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)

// CreateTemplate adds templates/{type}.{suffix}.json, copied from an
// existing JSON template (with the draft applied) or the type's default.
func (s *Service) CreateTemplate(ctx context.Context, id uuid.UUID, typ, suffix, from string) (string, error) {
	if err := authz.Require(ctx, authz.ThemesCustomize); err != nil {
		return "", err
	}
	if !templateTypes[typ] || !suffixRe.MatchString(suffix) {
		return "", ErrTemplate
	}
	p := "templates/" + typ + "." + suffix + ".json"
	if from == "" {
		from = "templates/" + typ + ".json"
	}
	if !strings.HasPrefix(from, "templates/") || !strings.HasSuffix(from, ".json") {
		return "", ErrNotEditable
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, true); err != nil {
			return err
		}
		if cur, err := currentFile(ctx, tx, id, p); err != nil {
			return err
		} else if cur != nil {
			return ErrFileExists
		}
		files, err := s.files(ctx, tx, id, false)
		if err != nil {
			return err
		}
		if d, err := loadDraft(ctx, tx, id, false); err != nil {
			return err
		} else if d != nil && d.files[from] != nil {
			files[from] = d.files[from]
		}
		src, ok := files[from]
		if !ok {
			src = []byte(`{"sections":{},"order":[]}`)
		}
		pretty := &bytes.Buffer{}
		if json.Indent(pretty, src, "", "  ") != nil {
			pretty = bytes.NewBuffer(src)
		}
		files[p] = pretty.Bytes()
		if probs := themepkg.Errors(themepkg.CheckFile(files, p)); len(probs) > 0 {
			return InvalidTheme(probs)
		}
		if err := s.putRaw(ctx, tx, id, p, pretty.Bytes()); err != nil {
			return err
		}
		return s.changed(ctx, tx, id, "theme.template_created", map[string]any{"path": p, "from": from})
	})
	s.announce(ctx, err, id, "theme.template_created", map[string]any{"path": p})
	return p, err
}

// ---------- preview links ----------

const shareTTL = 7 * 24 * time.Hour

// ShareLink is a preview link for an unpublished theme, valid for 7 days
// (to send a client for approval).
func (s *Service) ShareLink(ctx context.Context, id uuid.UUID, storefrontURL string) (Preview, error) {
	if err := authz.Require(ctx, authz.ThemesView); err != nil {
		return Preview{}, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := getTheme(ctx, tx, id, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "theme.preview_link_created", ResourceType: "theme", ResourceID: id.String()})
	})
	if err != nil {
		return Preview{}, err
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return Preview{}, err
	}
	token := hex.EncodeToString(b)
	if err := s.rc.Set(ctx, cache.ForStore(current(ctx).ID).Key("theme_preview", token), id.String(), shareTTL).Err(); err != nil {
		return Preview{}, err
	}
	return Preview{URL: strings.TrimRight(storefrontURL, "/") + "/?preview_theme=" + token, ExpiresAt: time.Now().Add(shareTTL)}, nil
}
