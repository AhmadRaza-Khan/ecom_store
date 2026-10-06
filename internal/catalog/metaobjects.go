package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/catalog/catalogdb"
	"github.com/ecom-platform/ecom/internal/outbox"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/store"
)

const maxMetaobjectFields = 40

var (
	ErrMetaobjectTypeNotFound = errs.NotFound("metaobject_definition_not_found", "Metaobject definition not found.")
	ErrMetaobjectNotFound     = errs.NotFound("metaobject_not_found", "Metaobject not found.")
)

type FieldDef struct {
	Key         string      `json:"key"`
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	Type        string      `json:"type"`
	Required    bool        `json:"required"`
	Validations Validations `json:"validations"`
}

type Capabilities struct {
	Publishable  bool `json:"publishable"`
	Renderable   bool `json:"renderable"` // own storefront URL + template (18)
	Translatable bool `json:"translatable"`
}

type MetaobjectDefinitionInput struct {
	Type             string       `json:"type"`
	Name             string       `json:"name"`
	Description      string       `json:"description"`
	Fields           []FieldDef   `json:"fields"`
	DisplayNameField string       `json:"display_name_field"`
	Capabilities     Capabilities `json:"capabilities"`
	StorefrontAccess bool         `json:"storefront_access"`
	Version          int32        `json:"version"`
}

type MetaobjectDefinition struct {
	ID               uuid.UUID    `json:"id"`
	Type             string       `json:"type"`
	Name             string       `json:"name"`
	Description      string       `json:"description"`
	Fields           []FieldDef   `json:"fields"`
	DisplayNameField string       `json:"display_name_field"`
	Capabilities     Capabilities `json:"capabilities"`
	StorefrontAccess bool         `json:"storefront_access"`
	EntriesCount     int64        `json:"entries_count"`
	Version          int32        `json:"version"`
}

func moDefView(d catalogdb.MetaobjectDefinition) MetaobjectDefinition {
	out := MetaobjectDefinition{ID: d.ID, Type: d.Type, Name: d.Name, Description: d.Description, Fields: []FieldDef{},
		DisplayNameField: d.DisplayNameField, StorefrontAccess: d.StorefrontAccess, Version: d.Version}
	_ = json.Unmarshal(d.Fields, &out.Fields)
	_ = json.Unmarshal(d.Capabilities, &out.Capabilities)
	return out
}

func (in *MetaobjectDefinitionInput) validate() error {
	in.Name = clean(in.Name, 255)
	if in.Name == "" {
		return fieldErr("name", "required", "Enter a name.")
	}
	if len(in.Fields) == 0 || len(in.Fields) > maxMetaobjectFields {
		return fieldErr("fields", "count", "Add 1 to 40 fields.")
	}
	seen := map[string]bool{}
	for i := range in.Fields {
		f := &in.Fields[i]
		f.Name = clean(f.Name, 255)
		switch {
		case !keyRe.MatchString(f.Key) || seen[f.Key]:
			return fieldErr("fields["+itoa(i)+"].key", "invalid", "Field keys must be unique lowercase letters, numbers and _.")
		case f.Name == "":
			return fieldErr("fields["+itoa(i)+"].name", "required", "Enter a field name.")
		case !ValidType(f.Type):
			return fieldErr("fields["+itoa(i)+"].type", "invalid", "Unknown type.")
		}
		if err := validateValidations(f.Validations); err != nil {
			return err
		}
		seen[f.Key] = true
	}
	if in.DisplayNameField == "" {
		in.DisplayNameField = in.Fields[0].Key
	}
	if !seen[in.DisplayNameField] {
		return fieldErr("display_name_field", "invalid", "Choose one of the fields.")
	}
	return nil
}

func (s *Service) ListMetaobjectDefinitions(ctx context.Context) ([]MetaobjectDefinition, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	out := []MetaobjectDefinition{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *catalogdb.Queries) error {
		rows, err := q.ListMetaobjectDefinitions(ctx)
		if err != nil {
			return err
		}
		for _, d := range rows {
			v := moDefView(d)
			if v.EntriesCount, err = q.CountMetaobjectsOfDefinition(ctx, d.ID); err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

func (s *Service) CreateMetaobjectDefinition(ctx context.Context, in MetaobjectDefinitionInput) (MetaobjectDefinition, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return MetaobjectDefinition{}, err
	}
	in.Type = strings.TrimSpace(in.Type)
	if !namespaceRe.MatchString(in.Type) {
		return MetaobjectDefinition{}, fieldErr("type", "invalid", "Types use 2-64 lowercase letters, numbers and _.")
	}
	if err := in.validate(); err != nil {
		return MetaobjectDefinition{}, err
	}
	var out MetaobjectDefinition
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		fields, _ := json.Marshal(in.Fields)
		caps, _ := json.Marshal(in.Capabilities)
		d, err := q.InsertMetaobjectDefinition(ctx, catalogdb.InsertMetaobjectDefinitionParams{StoreID: tx.StoreID(), ID: ids.New(),
			Type: in.Type, Name: in.Name, Description: clean(in.Description, 1000), Fields: fields, DisplayNameField: in.DisplayNameField,
			Capabilities: caps, StorefrontAccess: in.StorefrontAccess})
		if isUnique(err, "") {
			return fieldErr("type", "taken", "A definition of this type already exists.")
		}
		if err != nil {
			return err
		}
		out = moDefView(d)
		return audit.Write(ctx, tx, audit.Entry{Action: "metaobject_definition.created", ResourceType: "metaobject_definition",
			ResourceID: d.ID.String(), Metadata: map[string]any{"type": d.Type}})
	})
	return out, err
}

// UpdateMetaobjectDefinition: the type is fixed; fields can be added, edited
// or removed (removed fields drop out of entries on their next save).
func (s *Service) UpdateMetaobjectDefinition(ctx context.Context, id uuid.UUID, in MetaobjectDefinitionInput) (MetaobjectDefinition, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return MetaobjectDefinition{}, err
	}
	if err := in.validate(); err != nil {
		return MetaobjectDefinition{}, err
	}
	var out MetaobjectDefinition
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		cur, err := q.GetMetaobjectDefinition(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMetaobjectTypeNotFound
		}
		if err != nil {
			return err
		}
		// A field's type can't change while entries hold values of the old type.
		old := moDefView(cur)
		for _, f := range in.Fields {
			for _, o := range old.Fields {
				if o.Key == f.Key && o.Type != f.Type {
					return fieldErr("fields", "type_change", "Field types can't be changed. Add a new field instead.")
				}
			}
		}
		fields, _ := json.Marshal(in.Fields)
		caps, _ := json.Marshal(in.Capabilities)
		d, err := q.UpdateMetaobjectDefinition(ctx, catalogdb.UpdateMetaobjectDefinitionParams{ID: id, Name: in.Name,
			Description: clean(in.Description, 1000), Fields: fields, DisplayNameField: in.DisplayNameField, Capabilities: caps,
			StorefrontAccess: in.StorefrontAccess, Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "This definition was changed by someone else.")
		}
		if err != nil {
			return err
		}
		out = moDefView(d)
		return audit.Write(ctx, tx, audit.Entry{Action: "metaobject_definition.updated", ResourceType: "metaobject_definition",
			ResourceID: id.String(), Changes: audit.Diff(old, out)})
	})
	return out, err
}

func (s *Service) DeleteMetaobjectDefinition(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		n, err := q.CountMetaobjectsOfDefinition(ctx, id)
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.Conflict("definition_in_use", "Delete this definition's entries first.")
		}
		if deleted, err := q.DeleteMetaobjectDefinition(ctx, id); err != nil {
			return err
		} else if deleted == 0 {
			return ErrMetaobjectTypeNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "metaobject_definition.deleted", ResourceType: "metaobject_definition", ResourceID: id.String()})
	})
}

// ---------- entries ----------

type MetaobjectInput struct {
	Handle  string                     `json:"handle"`
	Fields  map[string]json.RawMessage `json:"fields"`
	Status  string                     `json:"status"`
	Version int32                      `json:"version"`
}

type Metaobject struct {
	ID          uuid.UUID                  `json:"id"`
	Type        string                     `json:"type"`
	Handle      string                     `json:"handle"`
	DisplayName string                     `json:"display_name"`
	Fields      map[string]json.RawMessage `json:"fields"`
	Status      string                     `json:"status"`
	UpdatedAt   time.Time                  `json:"updated_at"`
	Version     int32                      `json:"version"`
}

func moView(m catalogdb.Metaobject, def MetaobjectDefinition) Metaobject {
	out := Metaobject{ID: m.ID, Type: m.Type, Handle: m.Handle, Fields: map[string]json.RawMessage{}, Status: string(m.Status),
		UpdatedAt: m.UpdatedAt, Version: m.Version}
	_ = json.Unmarshal(m.Fields, &out.Fields)
	var name string
	if raw, ok := out.Fields[def.DisplayNameField]; ok && json.Unmarshal(raw, &name) == nil {
		out.DisplayName = name
	}
	if out.DisplayName == "" {
		out.DisplayName = m.Handle
	}
	return out
}

// validateEntry checks fields against the definition; unknown keys are dropped.
func validateEntry(ctx context.Context, tx db.TenantTx, def MetaobjectDefinition, in map[string]json.RawMessage) ([]byte, error) {
	out := map[string]json.RawMessage{}
	for _, f := range def.Fields {
		raw, ok := in[f.Key]
		if !ok || len(raw) == 0 || string(raw) == "null" || string(raw) == `""` {
			if f.Required {
				return nil, fieldErr("fields."+f.Key, "required", f.Name+" is required.")
			}
			continue
		}
		v, err := validateValue(ctx, f.Type, f.Validations, raw, checkRefs(tx))
		if err != nil {
			return nil, fieldErr("fields."+f.Key, "invalid", f.Name+": "+err.Error()+".")
		}
		out[f.Key] = v
	}
	return json.Marshal(out)
}

func (s *Service) definitionByType(ctx context.Context, q *catalogdb.Queries, typ string) (MetaobjectDefinition, error) {
	d, err := q.GetMetaobjectDefinitionByType(ctx, typ)
	if errors.Is(err, pgx.ErrNoRows) {
		return MetaobjectDefinition{}, ErrMetaobjectTypeNotFound
	}
	return moDefView(d), err
}

func (s *Service) ListMetaobjects(ctx context.Context, typ string, limit int, after string) ([]Metaobject, PageInfo, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, PageInfo{}, err
	}
	limit = clampLimit(limit)
	p := catalogdb.ListMetaobjectsParams{Type: typ, Lim: int32(limit + 1)} //nolint:gosec // clamped
	if after != "" {
		t, id, err := decodeTimeCursor(after)
		if err != nil {
			return nil, PageInfo{}, err
		}
		p.AfterUpdated, p.AfterID = &t, &id
	}
	out := []Metaobject{}
	var info PageInfo
	err := s.inStore(ctx, func(_ db.TenantTx, q *catalogdb.Queries) error {
		def, err := s.definitionByType(ctx, q, typ)
		if err != nil {
			return err
		}
		rows, err := q.ListMetaobjects(ctx, p)
		if err != nil {
			return err
		}
		if len(rows) > limit {
			rows, info.HasNextPage = rows[:limit], true
			info.EndCursor = encodeTimeCursor(rows[limit-1].UpdatedAt, rows[limit-1].ID)
		}
		for _, m := range rows {
			out = append(out, moView(m, def))
		}
		return nil
	})
	return out, info, err
}

func (s *Service) CreateMetaobject(ctx context.Context, typ string, in MetaobjectInput) (Metaobject, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Metaobject{}, err
	}
	var out Metaobject
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		def, err := s.definitionByType(ctx, q, typ)
		if err != nil {
			return err
		}
		fields, err := validateEntry(ctx, tx, def, in.Fields)
		if err != nil {
			return err
		}
		handle := strings.ToLower(strings.TrimSpace(in.Handle))
		if handle == "" {
			var name string
			_ = json.Unmarshal(in.Fields[def.DisplayNameField], &name)
			handle = cmpOr(store.Slugify(name), typ+"-"+ids.New().String()[:8])
			handle = strings.ReplaceAll(handle, "_", "-")
		}
		if !handleRe.MatchString(handle) {
			return fieldErr("handle", "invalid", "Use lowercase letters, numbers and hyphens.")
		}
		status := catalogdb.MetaobjectStatus(cmpOr(in.Status, "active"))
		if status != catalogdb.MetaobjectStatusActive && status != catalogdb.MetaobjectStatusDraft {
			return fieldErr("status", "invalid", "Status must be active or draft.")
		}
		m, err := q.InsertMetaobject(ctx, catalogdb.InsertMetaobjectParams{StoreID: tx.StoreID(), ID: ids.New(), DefinitionID: def.ID,
			Type: typ, Handle: handle, Fields: fields, Status: status})
		if isUnique(err, "") {
			return fieldErr("handle", "taken", "Another entry already uses this handle.")
		}
		if err != nil {
			return err
		}
		out = moView(m, def)
		if err := audit.Write(ctx, tx, audit.Entry{Action: "metaobject.created", ResourceType: "metaobject", ResourceID: m.ID.String(),
			Metadata: map[string]any{"type": typ, "handle": handle}}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "metaobject.created", outbox.Resource{Type: "metaobject", ID: m.ID.String()}, map[string]string{"type": typ})
	})
	return out, err
}

func (s *Service) UpdateMetaobject(ctx context.Context, id uuid.UUID, in MetaobjectInput) (Metaobject, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Metaobject{}, err
	}
	var out Metaobject
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		cur, err := q.GetMetaobject(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMetaobjectNotFound
		}
		if err != nil {
			return err
		}
		def, err := s.definitionByType(ctx, q, cur.Type)
		if err != nil {
			return err
		}
		fields, err := validateEntry(ctx, tx, def, in.Fields)
		if err != nil {
			return err
		}
		handle := cmpOr(strings.ToLower(strings.TrimSpace(in.Handle)), cur.Handle)
		if !handleRe.MatchString(handle) {
			return fieldErr("handle", "invalid", "Use lowercase letters, numbers and hyphens.")
		}
		status := catalogdb.MetaobjectStatus(cmpOr(in.Status, string(cur.Status)))
		if status != catalogdb.MetaobjectStatusActive && status != catalogdb.MetaobjectStatusDraft {
			return fieldErr("status", "invalid", "Status must be active or draft.")
		}
		m, err := q.UpdateMetaobject(ctx, catalogdb.UpdateMetaobjectParams{ID: id, Handle: handle, Fields: fields, Status: status, Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "This entry was changed by someone else.")
		}
		if isUnique(err, "") {
			return fieldErr("handle", "taken", "Another entry already uses this handle.")
		}
		if err != nil {
			return err
		}
		out = moView(m, def)
		if err := audit.Write(ctx, tx, audit.Entry{Action: "metaobject.updated", ResourceType: "metaobject", ResourceID: id.String(),
			Changes: audit.Diff(moView(cur, def), out)}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "metaobject.updated", outbox.Resource{Type: "metaobject", ID: id.String()}, map[string]string{"type": cur.Type})
	})
	return out, err
}

func (s *Service) GetMetaobject(ctx context.Context, id uuid.UUID) (Metaobject, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Metaobject{}, err
	}
	var out Metaobject
	err := s.inStore(ctx, func(_ db.TenantTx, q *catalogdb.Queries) error {
		m, err := q.GetMetaobject(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMetaobjectNotFound
		}
		if err != nil {
			return err
		}
		def, err := s.definitionByType(ctx, q, m.Type)
		out = moView(m, def)
		return err
	})
	return out, err
}

func (s *Service) DeleteMetaobject(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		m, err := q.GetMetaobject(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMetaobjectNotFound
		}
		if err != nil {
			return err
		}
		if _, err := q.DeleteMetaobject(ctx, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "metaobject.deleted", ResourceType: "metaobject", ResourceID: id.String(),
			Metadata: map[string]any{"type": m.Type, "handle": m.Handle}}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "metaobject.deleted", outbox.Resource{Type: "metaobject", ID: id.String()}, map[string]string{"type": m.Type})
	})
}
