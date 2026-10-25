package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/ai/validate"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/theme"
)

// A changeset is what one AI job changed (brief section 7). Theme files
// were written to the theme editor's draft as the job went; content values
// wait here until Apply. Apply saves the draft and writes content through
// the owning services; Undo puts back what was there before.

type Item struct {
	ID          uuid.UUID       `json:"id"`
	Kind        string          `json:"kind"` // theme_file | new_file | content
	Path        string          `json:"path,omitempty"`
	Target      *Target         `json:"target,omitempty"`
	Label       string          `json:"label"`
	Before      json.RawMessage `json:"before"`
	After       json.RawMessage `json:"after"`
	Accepted    bool            `json:"accepted"`
	baseVersion *int
	saved       *string
}

type Changeset struct {
	ID        uuid.UUID  `json:"id"`
	JobID     uuid.UUID  `json:"job_id"`
	ThemeID   *uuid.UUID `json:"theme_id"`
	Status    string     `json:"status"` // draft | applied | discarded | undone
	AppliedAt *time.Time `json:"applied_at"`
	UndoneAt  *time.Time `json:"undone_at"`
	Summary   []string   `json:"summary"` // plain language, one line per change
	Items     []Item     `json:"items"`
}

// Conflict: someone changed the same thing after the AI did.
type Conflict struct {
	ItemID uuid.UUID `json:"item_id"`
	Label  string    `json:"label"`
	Reason string    `json:"reason"`
}

var (
	ErrChangesetClosed = errs.Conflict("ai_changeset_closed", "These changes were already applied or discarded.")
	ErrNotApplied      = errs.Conflict("ai_changeset_not_applied", "Only applied changes can be undone.")
)

func ensureChangeset(ctx context.Context, tx db.TenantTx, job Job, themeID *uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `INSERT INTO ai_changesets (store_id, id, job_id, session_id, theme_id) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (store_id, job_id) DO UPDATE SET updated_at = now() RETURNING id`,
		tx.StoreID(), ids.New(), job.ID, job.SessionID, themeID).Scan(&id)
	return id, err
}

// recordThemeFile notes a draft file the job changed: before is kept from
// the first change, after follows every change.
func recordThemeFile(ctx context.Context, tx db.TenantTx, csID uuid.UUID, path string, before, after []byte, draftVersion int, label string) error {
	_, err := tx.Exec(ctx, `INSERT INTO ai_changeset_items (store_id, id, changeset_id, position, kind, path, label, before, after, base_version)
		VALUES ($1, $2, $3, (SELECT coalesce(max(position), 0) + 1 FROM ai_changeset_items WHERE changeset_id = $3), 'theme_file', $4, $5, $6, $7, $8)
		ON CONFLICT (store_id, changeset_id, kind, path, resource_type, resource_id, field, locale)
		DO UPDATE SET after = excluded.after, base_version = excluded.base_version`,
		tx.StoreID(), ids.New(), csID, path, label, jsonOrNull(before), jsonOrNull(after), draftVersion)
	return err
}

func recordNewFile(ctx context.Context, tx db.TenantTx, csID uuid.UUID, path, src, label string) error {
	raw, _ := json.Marshal(src)
	_, err := tx.Exec(ctx, `INSERT INTO ai_changeset_items (store_id, id, changeset_id, position, kind, path, label, after)
		VALUES ($1, $2, $3, (SELECT coalesce(max(position), 0) + 1 FROM ai_changeset_items WHERE changeset_id = $3), 'new_file', $4, $5, $6)
		ON CONFLICT (store_id, changeset_id, kind, path, resource_type, resource_id, field, locale) DO UPDATE SET after = excluded.after`,
		tx.StoreID(), ids.New(), csID, path, label, raw)
	return err
}

// recordContent notes a content value; before and the object version are
// kept from the first time the job touched the field.
func recordContent(ctx context.Context, tx db.TenantTx, csID uuid.UUID, t Target, label, before, after string, version int) error {
	b, _ := json.Marshal(before)
	a, _ := json.Marshal(after)
	_, err := tx.Exec(ctx, `INSERT INTO ai_changeset_items (store_id, id, changeset_id, position, kind, resource_type, resource_id, field, locale, label, before, after, base_version)
		VALUES ($1, $2, $3, (SELECT coalesce(max(position), 0) + 1 FROM ai_changeset_items WHERE changeset_id = $3), 'content', $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (store_id, changeset_id, kind, path, resource_type, resource_id, field, locale)
		DO UPDATE SET after = excluded.after, label = excluded.label, accepted = true`,
		tx.StoreID(), ids.New(), csID, t.Resource, t.ID, t.Field, t.Locale, label, b, a, version)
	return err
}

func jsonOrNull(b []byte) any {
	if b == nil {
		return nil
	}
	return json.RawMessage(b)
}

func loadChangeset(ctx context.Context, tx db.TenantTx, id uuid.UUID, lock bool) (Changeset, error) {
	q := `SELECT id, job_id, theme_id, status, applied_at, undone_at FROM ai_changesets WHERE id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	var c Changeset
	err := tx.QueryRow(ctx, q, id).Scan(&c.ID, &c.JobID, &c.ThemeID, &c.Status, &c.AppliedAt, &c.UndoneAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrChangesetNotFound
	}
	if err != nil {
		return c, err
	}
	rows, err := tx.Query(ctx, `SELECT id, kind, path, resource_type, resource_id, field, locale, label, before, after, accepted, base_version, saved
		FROM ai_changeset_items WHERE changeset_id = $1 ORDER BY position`, id)
	if err != nil {
		return c, err
	}
	c.Items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Item, error) {
		var it Item
		var res, rid, field, loc string
		err := r.Scan(&it.ID, &it.Kind, &it.Path, &res, &rid, &field, &loc, &it.Label, &it.Before, &it.After, &it.Accepted, &it.baseVersion, &it.saved)
		if it.Kind == "content" {
			it.Target = &Target{Resource: res, ID: rid, Field: field, Locale: loc}
		}
		return it, err
	})
	if err != nil {
		return c, err
	}
	if c.Items == nil {
		c.Items = []Item{}
	}
	c.Summary = summarize(c.Items)
	return c, nil
}

// ---------- the merchant's view ----------

// Changeset returns a job's changes with a plain-language summary.
func (s *Service) Changeset(ctx context.Context, id uuid.UUID) (Changeset, error) {
	var out Changeset
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = loadChangeset(ctx, tx, id, false)
		if err != nil {
			return err
		}
		return s.ownJob(ctx, tx, out.JobID)
	})
	return out, err
}

// ownJob: changes belong to the conversation's owner.
func (s *Service) ownJob(ctx context.Context, tx db.TenantTx, jobID uuid.UUID) error {
	j, err := getJob(ctx, tx, jobID, false)
	if err != nil {
		return err
	}
	_, err = getSession(ctx, tx, j.SessionID, audit.ActorFrom(ctx).ID, false)
	if errors.Is(err, ErrSessionNotFound) {
		return ErrChangesetNotFound
	}
	return err
}

// SetAccepted accepts or rejects content rows before Apply (bulk tables).
func (s *Service) SetAccepted(ctx context.Context, csID uuid.UUID, itemIDs []uuid.UUID, accepted bool) (Changeset, error) {
	var out Changeset
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := loadChangeset(ctx, tx, csID, true)
		if err != nil {
			return err
		}
		if err := s.ownJob(ctx, tx, c.JobID); err != nil {
			return err
		}
		if c.Status != "draft" {
			return ErrChangesetClosed
		}
		if _, err := tx.Exec(ctx, `UPDATE ai_changeset_items SET accepted = $3 WHERE changeset_id = $1 AND id = ANY($2) AND kind = 'content'`,
			csID, itemIDs, accepted); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "ai.changeset.reviewed", ResourceType: "ai_changeset", ResourceID: csID.String(),
			Metadata: map[string]any{"items": len(itemIDs), "accepted": accepted}}); err != nil {
			return err
		}
		out, err = loadChangeset(ctx, tx, csID, false)
		return err
	})
	return out, err
}

// ---------- summary ----------

func summarize(items []Item) []string {
	var out []string
	content := map[string][]string{} // label -> fields
	var order []string
	for _, it := range items {
		switch it.Kind {
		case "theme_file":
			out = append(out, themeSummary(it)...)
		case "new_file":
			out = append(out, "New section: "+it.Label)
		case "content":
			if !it.Accepted {
				continue
			}
			obj, _, _ := strings.Cut(it.Label, ": ")
			if _, ok := content[obj]; !ok {
				order = append(order, obj)
			}
			f := fieldName(it.Target.Field)
			if it.Target.Locale == "ar" {
				f += " (Arabic)"
			}
			content[obj] = append(content[obj], f)
		}
	}
	for _, obj := range order {
		out = append(out, obj+": "+strings.Join(content[obj], ", ")+" rewritten")
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func fieldName(f string) string {
	return map[string]string{"title": "title", "body_html": "description", "seo_title": "meta title",
		"seo_description": "meta description", "handle": "URL handle", "alt": "image alt text",
		"home_title": "home page meta title", "home_description": "home page meta description"}[f]
}

type tplDoc struct {
	Sections map[string]struct {
		Type     string         `json:"type"`
		Settings map[string]any `json:"settings"`
		Disabled bool           `json:"disabled"`
		Blocks   map[string]any `json:"blocks"`
	} `json:"sections"`
	Order   []string       `json:"order"`
	Current map[string]any `json:"current"`
}

// themeSummary describes a draft file's change in plain words.
func themeSummary(it Item) []string {
	where := templateName(it.Path)
	var b, a tplDoc
	_ = json.Unmarshal(it.Before, &b)
	_ = json.Unmarshal(it.After, &a)
	if it.Path == "config/settings_data.json" {
		var changed []string
		for k, v := range a.Current {
			if !jsonEqual(v, b.Current[k]) {
				changed = append(changed, strings.ReplaceAll(k, "_", " "))
			}
		}
		sort.Strings(changed)
		if len(changed) == 0 {
			return nil
		}
		if len(changed) > 6 {
			changed = append(changed[:6], fmt.Sprintf("%d more", len(changed)-6))
		}
		return []string{"Theme settings: " + strings.Join(changed, ", ")}
	}
	var out []string
	for _, k := range a.Order {
		if _, ok := b.Sections[k]; !ok {
			out = append(out, fmt.Sprintf("%s: added section %q", where, a.Sections[k].Type))
		}
	}
	for _, k := range b.Order {
		if _, ok := a.Sections[k]; !ok {
			out = append(out, fmt.Sprintf("%s: removed section %q", where, b.Sections[k].Type))
		}
	}
	for k, sa := range a.Sections {
		sb, ok := b.Sections[k]
		if !ok {
			continue
		}
		var changed []string
		for sk, v := range sa.Settings {
			if !jsonEqual(v, sb.Settings[sk]) {
				changed = append(changed, strings.ReplaceAll(sk, "_", " "))
			}
		}
		for sk := range sb.Settings {
			if _, ok := sa.Settings[sk]; !ok {
				changed = append(changed, strings.ReplaceAll(sk, "_", " "))
			}
		}
		if sa.Disabled != sb.Disabled {
			changed = append(changed, map[bool]string{true: "hidden", false: "shown"}[sa.Disabled])
		}
		if !jsonEqual(sa.Blocks, sb.Blocks) {
			changed = append(changed, "blocks")
		}
		if len(changed) > 0 {
			sort.Strings(changed)
			out = append(out, fmt.Sprintf("%s: %s section: %s changed", where, sa.Type, strings.Join(changed, ", ")))
		}
	}
	common := func(order []string, other map[string]struct {
		Type     string         `json:"type"`
		Settings map[string]any `json:"settings"`
		Disabled bool           `json:"disabled"`
		Blocks   map[string]any `json:"blocks"`
	}) []string {
		var c []string
		for _, k := range order {
			if _, ok := other[k]; ok {
				c = append(c, k)
			}
		}
		return c
	}
	if !slices.Equal(common(a.Order, b.Sections), common(b.Order, a.Sections)) {
		out = append(out, where+": sections reordered")
	}
	sort.Strings(out)
	return out
}

func templateName(p string) string {
	switch {
	case p == "templates/index.json":
		return "Home"
	case strings.HasPrefix(p, "templates/"):
		base := strings.TrimSuffix(strings.TrimPrefix(p, "templates/"), ".json")
		return strings.ToUpper(base[:1]) + strings.ReplaceAll(base[1:], ".", " ")
	case strings.HasPrefix(p, "sections/"):
		return strings.Title(strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(p, "sections/"), ".json"), "-", " ")) //nolint:staticcheck // ASCII names
	}
	return p
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func compact(b []byte) []byte {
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

// ---------- apply / discard / undo ----------

// ApplyInput resolves conflicts: per item, "ai" (use the AI's version) or
// "mine" (keep the other change and skip this item).
type ApplyInput struct {
	Resolve map[uuid.UUID]string `json:"resolve"`
}

// ApplyResult is Apply's outcome; Conflicts is set (and nothing applied)
// when someone changed the same things after the AI did.
type ApplyResult struct {
	Changeset Changeset  `json:"changeset"`
	Conflicts []Conflict `json:"conflicts,omitempty"`
	Issues    []any      `json:"issues,omitempty"`
}

// draftDoc is a file's current document in the theme's draft (or the saved
// file when the draft doesn't have it).
func (s *Service) draftDocs(ctx context.Context, themeID uuid.UUID, paths []string) (map[string][]byte, int, error) {
	out := map[string][]byte{}
	version := 0
	done := map[string]bool{}
	for _, p := range paths {
		if done[p] {
			continue
		}
		tpl := "templates/index.json"
		if strings.HasPrefix(p, "templates/") {
			tpl = p
		}
		st, err := s.Themes.State(ctx, themeID, tpl)
		if err != nil {
			return nil, 0, err
		}
		version = st.Draft.Version
		for fp, b := range st.Files {
			out[fp] = compact(b)
			done[fp] = true
		}
	}
	return out, version, nil
}

// Apply makes the changes live (brief section 7): one atomic step per kind;
// a theme save and the content writes. It refuses while validation errors
// remain and reports conflicts instead of overwriting them.
func (s *Service) Apply(ctx context.Context, csID uuid.UUID, in ApplyInput) (ApplyResult, error) {
	var c Changeset
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if c, err = loadChangeset(ctx, tx, csID, false); err != nil {
			return err
		}
		return s.ownJob(ctx, tx, c.JobID)
	}); err != nil {
		return ApplyResult{}, err
	}
	if c.Status != "draft" {
		return ApplyResult{}, ErrChangesetClosed
	}
	if issues := s.validateChangeset(ctx, c); len(issues) > 0 {
		out := ApplyResult{Changeset: c}
		for _, i := range issues {
			out.Issues = append(out.Issues, i)
		}
		return out, errs.Invalid("ai_changeset_invalid", "The changes still have problems: ask the AI to fix them, or discard them.")
	}

	// Conflicts.
	var conflicts []Conflict
	var themePaths []string
	for _, it := range c.Items {
		if it.Kind == "theme_file" {
			themePaths = append(themePaths, it.Path)
		}
	}
	var current map[string][]byte
	if len(themePaths) > 0 && c.ThemeID != nil {
		var err error
		if current, _, err = s.draftDocs(ctx, *c.ThemeID, themePaths); err != nil {
			return ApplyResult{}, err
		}
	}
	skip := map[uuid.UUID]bool{}
	for _, it := range c.Items {
		res := in.Resolve[it.ID]
		switch it.Kind {
		case "theme_file":
			if !bytes.Equal(current[it.Path], compact(it.After)) && res == "" {
				conflicts = append(conflicts, Conflict{ItemID: it.ID, Label: templateName(it.Path), Reason: "changed in the theme editor after the AI's change"})
			}
			if res == "mine" {
				skip[it.ID] = true
			}
		case "content":
			if !it.Accepted {
				continue
			}
			now, _, err := s.readField(ctx, *it.Target)
			if err != nil {
				return ApplyResult{}, err
			}
			var before, after string
			_ = json.Unmarshal(it.Before, &before)
			_ = json.Unmarshal(it.After, &after)
			if now != before && now != after && res == "" {
				conflicts = append(conflicts, Conflict{ItemID: it.ID, Label: it.Label, Reason: "changed by someone else after the AI read it"})
			}
			if res == "mine" {
				skip[it.ID] = true
			}
		}
	}
	if len(conflicts) > 0 {
		return ApplyResult{Changeset: c, Conflicts: conflicts}, nil
	}

	// Theme: keep the saved files for Undo, then save the draft.
	if len(themePaths) > 0 && c.ThemeID != nil {
		if err := s.inStore(ctx, func(tx db.TenantTx) error {
			for _, it := range c.Items {
				if it.Kind != "theme_file" || skip[it.ID] {
					continue
				}
				saved, err := s.Themes.ReadFile(ctx, *c.ThemeID, it.Path)
				var savedStr *string
				if err == nil {
					v := string(saved)
					savedStr = &v
				} else if !errors.Is(err, theme.ErrFileNotFound) {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE ai_changeset_items SET saved = $2 WHERE id = $1`, it.ID, savedStr); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return ApplyResult{}, err
		}
		for _, it := range c.Items {
			if it.Kind == "theme_file" && skip[it.ID] {
				// Keep the other person's version: put it back over the AI's in the draft.
				if _, err := s.Themes.ApplyDraft(ctx, *c.ThemeID, theme.DraftInput{Ops: []theme.Op{{Op: "set", File: it.Path, Path: "", Value: current[it.Path]}}}); err != nil {
					return ApplyResult{}, err
				}
			}
		}
		if _, err := s.Themes.SaveDraft(ctx, *c.ThemeID); err != nil && !errors.Is(err, theme.ErrNoDraft) {
			return ApplyResult{}, err
		}
	}

	// Content: primary-language values before translations (their source
	// fingerprint follows the new text), one write per object.
	if err := s.writeContent(ctx, c.Items, skip, false); err != nil {
		return ApplyResult{}, err
	}

	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE ai_changesets SET status = 'applied', applied_at = now(), applied_by = $2, updated_at = now() WHERE id = $1`,
			csID, audit.ActorFrom(ctx).ID); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "ai.changeset.applied", ResourceType: "ai_changeset", ResourceID: csID.String(),
			Metadata: map[string]any{"job_id": c.JobID.String(), "items": len(c.Items), "summary": c.Summary}}); err != nil {
			return err
		}
		var err error
		c, err = loadChangeset(ctx, tx, csID, false)
		return err
	})
	return ApplyResult{Changeset: c}, err
}

// writeContent writes accepted content items (after values, or before
// values when undoing), grouped by object and locale.
func (s *Service) writeContent(ctx context.Context, items []Item, skip map[uuid.UUID]bool, undo bool) error {
	type key struct{ res, id, loc string }
	groups := map[key]map[string]string{}
	var order []key
	for _, it := range items {
		if it.Kind != "content" || !it.Accepted || skip[it.ID] {
			continue
		}
		var v string
		src := it.After
		if undo {
			src = it.Before
		}
		_ = json.Unmarshal(src, &v)
		k := key{it.Target.Resource, it.Target.ID, it.Target.Locale}
		if _, ok := groups[k]; !ok {
			groups[k] = map[string]string{}
			order = append(order, k)
		}
		groups[k][it.Target.Field] = v
	}
	sort.SliceStable(order, func(i, j int) bool { return order[i].loc == "" && order[j].loc != "" })
	for _, k := range order {
		if err := s.writeFields(ctx, k.res, k.id, k.loc, groups[k]); err != nil {
			return fmt.Errorf("%s %s: %w", k.res, k.id, err)
		}
	}
	return nil
}

// Discard drops the job's changes: draft files go back to how they were
// before the job (unless someone changed them since), new section files go.
func (s *Service) Discard(ctx context.Context, csID uuid.UUID) (Changeset, error) {
	var c Changeset
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if c, err = loadChangeset(ctx, tx, csID, false); err != nil {
			return err
		}
		return s.ownJob(ctx, tx, c.JobID)
	}); err != nil {
		return c, err
	}
	if c.Status != "draft" {
		return c, ErrChangesetClosed
	}
	if err := s.revertDraft(ctx, c); err != nil {
		return c, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE ai_changesets SET status = 'discarded', updated_at = now() WHERE id = $1`, csID); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "ai.changeset.discarded", ResourceType: "ai_changeset", ResourceID: csID.String()}); err != nil {
			return err
		}
		var err error
		c, err = loadChangeset(ctx, tx, csID, false)
		return err
	})
	return c, err
}

// revertDraft puts the draft files the job touched back to their state
// before the job, where they still hold the AI's version.
func (s *Service) revertDraft(ctx context.Context, c Changeset) error {
	if c.ThemeID == nil {
		return nil
	}
	var paths []string
	for _, it := range c.Items {
		if it.Kind == "theme_file" {
			paths = append(paths, it.Path)
		}
	}
	if len(paths) > 0 {
		current, _, err := s.draftDocs(ctx, *c.ThemeID, paths)
		if err != nil {
			return err
		}
		var ops []theme.Op
		for _, it := range c.Items {
			if it.Kind != "theme_file" || !bytes.Equal(current[it.Path], compact(it.After)) {
				continue
			}
			if len(it.Before) > 0 && string(it.Before) != "null" {
				ops = append(ops, theme.Op{Op: "set", File: it.Path, Path: "", Value: it.Before})
			}
		}
		if len(ops) > 0 {
			if _, err := s.Themes.ApplyDraft(ctx, *c.ThemeID, theme.DraftInput{Ops: ops}); err != nil {
				return err
			}
		}
	}
	for _, it := range c.Items {
		if it.Kind == "new_file" {
			if err := s.Themes.DeleteFile(ctx, *c.ThemeID, it.Path); err != nil && !errors.Is(err, theme.ErrFileNotFound) {
				return err
			}
		}
	}
	return nil
}

// Undo restores what an applied changeset replaced (one click, brief
// section 7): the saved theme files and the content values from before.
func (s *Service) Undo(ctx context.Context, csID uuid.UUID) (Changeset, error) {
	var c Changeset
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if c, err = loadChangeset(ctx, tx, csID, false); err != nil {
			return err
		}
		return s.ownJob(ctx, tx, c.JobID)
	}); err != nil {
		return c, err
	}
	if c.Status != "applied" {
		return c, ErrNotApplied
	}
	if c.ThemeID != nil {
		var ops []theme.Op
		for _, it := range c.Items {
			if it.Kind == "theme_file" && it.saved != nil {
				ops = append(ops, theme.Op{Op: "set", File: it.Path, Path: "", Value: json.RawMessage(*it.saved)})
			}
		}
		if len(ops) > 0 {
			res, err := s.Themes.ApplyDraft(ctx, *c.ThemeID, theme.DraftInput{Ops: ops})
			if err != nil {
				return c, err
			}
			_ = res
			if _, err := s.Themes.SaveDraft(ctx, *c.ThemeID); err != nil && !errors.Is(err, theme.ErrNoDraft) {
				return c, err
			}
		}
	}
	// Content: only where the value is still the AI's (a later edit wins).
	skip := map[uuid.UUID]bool{}
	for _, it := range c.Items {
		if it.Kind != "content" || !it.Accepted {
			continue
		}
		now, _, err := s.readField(ctx, *it.Target)
		if err != nil {
			return c, err
		}
		var after string
		_ = json.Unmarshal(it.After, &after)
		if now != after {
			skip[it.ID] = true
		}
	}
	if err := s.writeContent(ctx, c.Items, skip, true); err != nil {
		return c, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE ai_changesets SET status = 'undone', undone_at = now(), updated_at = now() WHERE id = $1`, csID); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "ai.changeset.undone", ResourceType: "ai_changeset", ResourceID: csID.String(),
			Metadata: map[string]any{"job_id": c.JobID.String(), "kept_later_edits": len(skip)}}); err != nil {
			return err
		}
		var err error
		c, err = loadChangeset(ctx, tx, csID, false)
		return err
	})
	return c, err
}

var _ = authz.ThemesCustomize

// Validate runs every check on a changeset without applying it (evals,
// and the panel's "check again").
func (s *Service) Validate(ctx context.Context, csID uuid.UUID) ([]validate.Issue, error) {
	c, err := s.Changeset(ctx, csID)
	if err != nil {
		return nil, err
	}
	return s.validateChangeset(ctx, c), nil
}
