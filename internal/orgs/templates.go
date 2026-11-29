package orgs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Settings templates: shared content pushed to the org's stores. Policies
// (refund, privacy, terms, shipping, contact, legal) for now; each push
// writes the store's own policies, with the pusher's permissions there.

type PolicyText struct {
	Title    string `json:"title"`
	BodyHTML string `json:"body_html"`
}

type Template struct {
	ID       uuid.UUID             `json:"id"`
	Kind     string                `json:"kind"`
	Name     string                `json:"name"`
	Policies map[string]PolicyText `json:"policies"`
	Version  int                   `json:"version"`
	PushedAt *time.Time            `json:"pushed_at"`
}

type TemplateInput struct {
	Name     string                `json:"name"`
	Policies map[string]PolicyText `json:"policies"`
}

func (s *Service) Templates(ctx context.Context, a Actor, orgID uuid.UUID) ([]Template, error) {
	if _, err := s.require(ctx, a, orgID, builders...); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, kind, name, payload, version, pushed_at FROM org_settings_templates WHERE org_id = $1 ORDER BY name`, orgID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Template, error) {
		var t Template
		var raw []byte
		err := r.Scan(&t.ID, &t.Kind, &t.Name, &raw, &t.Version, &t.PushedAt)
		_ = json.Unmarshal(raw, &t.Policies)
		return t, err
	})
}

func (s *Service) SaveTemplate(ctx context.Context, a Actor, orgID uuid.UUID, id *uuid.UUID, in TemplateInput) (Template, error) {
	if _, err := s.require(ctx, a, orgID, builders...); err != nil {
		return Template{}, err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 {
		return Template{}, fieldErr("name", "required", "Give the template a name.")
	}
	for k, p := range in.Policies {
		if !slices.Contains(content.PolicyKinds, k) {
			return Template{}, fieldErr("policies."+k, "invalid", "Unknown policy.")
		}
		if strings.TrimSpace(p.Title) == "" || len(p.BodyHTML) > 512<<10 {
			return Template{}, fieldErr("policies."+k, "invalid", "Give the policy a title (and keep it under 512 KB).")
		}
	}
	raw, _ := json.Marshal(in.Policies)
	tid := ids.New()
	if id != nil {
		tid = *id
		tag, err := s.pool.Exec(ctx, `UPDATE org_settings_templates SET name = $3, payload = $4, version = version + 1 WHERE org_id = $1 AND id = $2`,
			orgID, tid, in.Name, raw)
		if err != nil {
			return Template{}, err
		}
		if tag.RowsAffected() == 0 {
			return Template{}, errs.NotFound("template_not_found", "Template not found.")
		}
	} else if _, err := s.pool.Exec(ctx, `INSERT INTO org_settings_templates (org_id, id, kind, name, payload) VALUES ($1, $2, 'policies', $3, $4)`,
		orgID, tid, in.Name, raw); err != nil {
		return Template{}, err
	}
	s.record(ctx, orgID, a, "org.template_saved", nil, map[string]any{"template_id": tid, "name": in.Name})
	list, err := s.Templates(ctx, a, orgID)
	for _, t := range list {
		if t.ID == tid {
			return t, err
		}
	}
	return Template{}, err
}

type PushResult struct {
	StoreID uuid.UUID `json:"store_id"`
	Name    string    `json:"name"`
	Pushed  bool      `json:"pushed"`
	Reason  string    `json:"reason,omitempty"` // no_access | error message
}

// Push writes the template's policies into stores (none given: all the
// org's), each with the pusher's own permissions there.
func (s *Service) Push(ctx context.Context, a Actor, orgID, templateID uuid.UUID, storeIDs []uuid.UUID) ([]PushResult, error) {
	if _, err := s.require(ctx, a, orgID, builders...); err != nil {
		return nil, err
	}
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT payload FROM org_settings_templates WHERE org_id = $1 AND id = $2`, orgID, templateID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errs.NotFound("template_not_found", "Template not found.")
	}
	if err != nil {
		return nil, err
	}
	var policies map[string]PolicyText
	_ = json.Unmarshal(raw, &policies)
	stores, err := s.orgStores(ctx, orgID)
	if err != nil {
		return nil, err
	}
	var out []PushResult
	for _, st := range stores {
		if len(storeIDs) > 0 && !slices.Contains(storeIDs, st.ID) {
			continue
		}
		r := PushResult{StoreID: st.ID, Name: st.Name}
		ok, err := s.inStore(ctx, a, st.ID, func(ctx context.Context, eff authz.Effective) error {
			cur, err := s.content.Policies(ctx)
			if err != nil {
				return err
			}
			for _, p := range cur {
				t, ok := policies[p.Kind]
				if !ok {
					continue
				}
				if _, err := s.content.UpdatePolicy(ctx, p.Kind, content.PolicyInput{Version: p.Version, Title: t.Title, BodyHTML: t.BodyHTML}); err != nil {
					return err
				}
			}
			return nil
		})
		switch {
		case !ok:
			r.Reason = "no_access"
		case err != nil:
			r.Reason = "error"
			var fe *errs.Error
			if errors.As(err, &fe) {
				r.Reason = fe.Message
			}
		default:
			r.Pushed = true
			store := st.ID
			s.record(ctx, orgID, a, "org.template_pushed", &store, map[string]any{"template_id": templateID})
		}
		out = append(out, r)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE org_settings_templates SET pushed_at = now() WHERE org_id = $1 AND id = $2`, orgID, templateID); err != nil {
		return out, err
	}
	return out, nil
}
