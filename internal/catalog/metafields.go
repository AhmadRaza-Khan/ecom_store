package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

var (
	ownerTypes  = map[string]bool{"product": true, "variant": true, "collection": true, "customer": true, "order": true, "page": true, "blog": true, "article": true, "store": true, "location": true, "company": true}
	namespaceRe = regexp.MustCompile(`^[a-z0-9_]{2,64}$`)
	keyRe       = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	// Owner types whose values can be edited today (others arrive with their modules).
	editableOwners = map[string]authz.Permission{"product": authz.ProductsEdit, "variant": authz.ProductsEdit,
		"collection": authz.ProductsEdit, "store": authz.SettingsGeneral, "customer": authz.CustomersEdit}
	viewableOwners = map[string]authz.Permission{"product": authz.ProductsView, "variant": authz.ProductsView,
		"collection": authz.ProductsView, "customer": authz.CustomersView} // store: any member
	ErrDefinitionNotFound = errs.NotFound("definition_not_found", "Definition not found.")
)

type DefinitionInput struct {
	OwnerType        string      `json:"owner_type"`
	Namespace        string      `json:"namespace"`
	Key              string      `json:"key"`
	Name             string      `json:"name"`
	Description      string      `json:"description"`
	Type             string      `json:"type"`
	Validations      Validations `json:"validations"`
	PinnedPosition   *int32      `json:"pinned_position"`
	StorefrontAccess bool        `json:"storefront_access"`
	Version          int32       `json:"version"`
}

type Definition struct {
	ID               uuid.UUID   `json:"id"`
	OwnerType        string      `json:"owner_type"`
	Namespace        string      `json:"namespace"`
	Key              string      `json:"key"`
	Name             string      `json:"name"`
	Description      string      `json:"description"`
	Type             string      `json:"type"`
	Validations      Validations `json:"validations"`
	PinnedPosition   *int32      `json:"pinned_position"`
	StorefrontAccess bool        `json:"storefront_access"`
	UpdatedAt        time.Time   `json:"updated_at"`
	Version          int32       `json:"version"`
}

func definitionView(d catalogdb.MetafieldDefinition) Definition {
	out := Definition{ID: d.ID, OwnerType: d.OwnerType, Namespace: d.Namespace, Key: d.Key, Name: d.Name, Description: d.Description,
		Type: d.Type, PinnedPosition: d.PinnedPosition, StorefrontAccess: d.StorefrontAccess, UpdatedAt: d.UpdatedAt, Version: d.Version}
	_ = json.Unmarshal(d.Validations, &out.Validations)
	return out
}

func validateValidations(v Validations) error {
	if v.Regex != "" {
		if len(v.Regex) > 500 {
			return fieldErr("validations.regex", "invalid", "The pattern is too long.")
		}
		if _, err := regexp.Compile(v.Regex); err != nil {
			return fieldErr("validations.regex", "invalid", "The pattern isn't valid.")
		}
	}
	if len(v.Choices) > 128 {
		return fieldErr("validations.choices", "too_many", "At most 128 choices.")
	}
	if v.Min != nil && v.Max != nil && *v.Min > *v.Max {
		return fieldErr("validations.min", "invalid", "Minimum is greater than maximum.")
	}
	return nil
}

// Definitions are managed in Settings > Custom data.
func (s *Service) ListDefinitions(ctx context.Context, ownerType string) ([]Definition, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return nil, err
	}
	out := []Definition{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *catalogdb.Queries) error {
		rows, err := q.ListMetafieldDefinitions(ctx, ownerType)
		for _, d := range rows {
			out = append(out, definitionView(d))
		}
		return err
	})
	return out, err
}

func (s *Service) CreateDefinition(ctx context.Context, in DefinitionInput) (Definition, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return Definition{}, err
	}
	in.Namespace, in.Key = strings.TrimSpace(in.Namespace), strings.TrimSpace(in.Key)
	if in.Namespace == "" {
		in.Namespace = "custom"
	}
	switch {
	case !ownerTypes[in.OwnerType]:
		return Definition{}, fieldErr("owner_type", "invalid", "Unknown resource type.")
	case !namespaceRe.MatchString(in.Namespace):
		return Definition{}, fieldErr("namespace", "invalid", "Namespaces use 2-64 lowercase letters, numbers and _.")
	case !keyRe.MatchString(in.Key):
		return Definition{}, fieldErr("key", "invalid", "Keys use lowercase letters, numbers and _.")
	case clean(in.Name, 255) == "":
		return Definition{}, fieldErr("name", "required", "Enter a name.")
	case !ValidType(in.Type):
		return Definition{}, fieldErr("type", "invalid", "Unknown type.")
	}
	if err := validateValidations(in.Validations); err != nil {
		return Definition{}, err
	}
	var out Definition
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		val, _ := json.Marshal(in.Validations)
		d, err := q.InsertMetafieldDefinition(ctx, catalogdb.InsertMetafieldDefinitionParams{StoreID: tx.StoreID(), ID: ids.New(),
			OwnerType: in.OwnerType, Namespace: in.Namespace, Key: in.Key, Name: clean(in.Name, 255), Description: clean(in.Description, 1000),
			Type: in.Type, Validations: val, PinnedPosition: in.PinnedPosition, StorefrontAccess: in.StorefrontAccess})
		if isUnique(err, "") {
			return fieldErr("key", "taken", "A definition with this namespace and key already exists.")
		}
		if err != nil {
			return err
		}
		out = definitionView(d)
		return audit.Write(ctx, tx, audit.Entry{Action: "metafield_definition.created", ResourceType: "metafield_definition",
			ResourceID: d.ID.String(), Metadata: map[string]any{"key": d.Namespace + "." + d.Key, "owner_type": d.OwnerType, "type": d.Type}})
	})
	return out, err
}

// UpdateDefinition: type and identity can't change (stored values depend on them).
func (s *Service) UpdateDefinition(ctx context.Context, id uuid.UUID, in DefinitionInput) (Definition, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return Definition{}, err
	}
	if clean(in.Name, 255) == "" {
		return Definition{}, fieldErr("name", "required", "Enter a name.")
	}
	if err := validateValidations(in.Validations); err != nil {
		return Definition{}, err
	}
	var out Definition
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		cur, err := q.GetMetafieldDefinition(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrDefinitionNotFound
		}
		if err != nil {
			return err
		}
		val, _ := json.Marshal(in.Validations)
		d, err := q.UpdateMetafieldDefinition(ctx, catalogdb.UpdateMetafieldDefinitionParams{ID: id, Name: clean(in.Name, 255),
			Description: clean(in.Description, 1000), Validations: val, PinnedPosition: in.PinnedPosition,
			StorefrontAccess: in.StorefrontAccess, Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "This definition was changed by someone else.")
		}
		if err != nil {
			return err
		}
		out = definitionView(d)
		return audit.Write(ctx, tx, audit.Entry{Action: "metafield_definition.updated", ResourceType: "metafield_definition",
			ResourceID: id.String(), Changes: audit.Diff(definitionView(cur), out)})
	})
	return out, err
}

// DeleteDefinition removes the definition; deleteValues also removes every
// stored value (otherwise values stay as unstructured metafields).
func (s *Service) DeleteDefinition(ctx context.Context, id uuid.UUID, deleteValues bool) error {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		d, err := q.DeleteMetafieldDefinition(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrDefinitionNotFound
		}
		if err != nil {
			return err
		}
		if deleteValues {
			if err := q.DeleteMetafieldsOfDefinition(ctx, catalogdb.DeleteMetafieldsOfDefinitionParams{OwnerType: d.OwnerType, Namespace: d.Namespace, Key: d.Key}); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "metafield_definition.deleted", ResourceType: "metafield_definition",
			ResourceID: id.String(), Metadata: map[string]any{"key": d.Namespace + "." + d.Key, "values_deleted": deleteValues}})
	})
}

// ---------- values ----------

type MetafieldInput struct {
	Namespace string          `json:"namespace"`
	Key       string          `json:"key"`
	Type      string          `json:"type"`  // required without a definition
	Value     json.RawMessage `json:"value"` // null deletes
}

type Metafield struct {
	ID        uuid.UUID       `json:"id"`
	Namespace string          `json:"namespace"`
	Key       string          `json:"key"`
	Type      string          `json:"type"`
	Value     json.RawMessage `json:"value"`
	UpdatedAt time.Time       `json:"updated_at"`
}

func metafieldView(m catalogdb.Metafield) Metafield {
	return Metafield{ID: m.ID, Namespace: m.Namespace, Key: m.Key, Type: m.Type, Value: m.Value, UpdatedAt: m.UpdatedAt}
}

func (s *Service) ownerExists(ctx context.Context, q *catalogdb.Queries, tx db.TenantTx, ownerType string, id uuid.UUID) error {
	var err error
	switch ownerType {
	case "product":
		_, err = q.GetProduct(ctx, id)
	case "variant":
		_, err = q.GetVariant(ctx, id)
	case "collection":
		_, err = q.GetCollection(ctx, id)
	case "store":
		if id != tx.StoreID() {
			err = pgx.ErrNoRows
		}
	case "customer":
		err = tx.QueryRow(ctx, "SELECT id FROM customers WHERE id = $1 AND deleted_at IS NULL", id).Scan(&id)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("owner_not_found", "The resource doesn't exist.")
	}
	return err
}

func (s *Service) Metafields(ctx context.Context, ownerType string, ownerID uuid.UUID) ([]Metafield, error) {
	if _, ok := editableOwners[ownerType]; !ok {
		return nil, errs.Invalid("unsupported_owner", "Metafields for this resource arrive with its module.")
	}
	if perm, ok := viewableOwners[ownerType]; ok {
		if err := authz.Require(ctx, perm); err != nil {
			return nil, err
		}
	}
	out := []Metafield{}
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		if err := s.ownerExists(ctx, q, tx, ownerType, ownerID); err != nil {
			return err
		}
		rows, err := q.OwnerMetafields(ctx, catalogdb.OwnerMetafieldsParams{OwnerType: ownerType, OwnerID: ownerID})
		for _, m := range rows {
			out = append(out, metafieldView(m))
		}
		return err
	})
	return out, err
}

// SetMetafields upserts (or with null value, deletes) values atomically.
func (s *Service) SetMetafields(ctx context.Context, ownerType string, ownerID uuid.UUID, in []MetafieldInput) ([]Metafield, error) {
	perm, ok := editableOwners[ownerType]
	if !ok {
		return nil, errs.Invalid("unsupported_owner", "Metafields for this resource arrive with its module.")
	}
	if err := authz.Require(ctx, perm); err != nil {
		return nil, err
	}
	if len(in) == 0 || len(in) > 100 {
		return nil, errs.Invalid("invalid_metafields", "Send 1 to 100 metafields.")
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		if err := s.ownerExists(ctx, q, tx, ownerType, ownerID); err != nil {
			return err
		}
		if err := s.writeMetafields(ctx, tx, q, ownerType, ownerID, in, "metafields"); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: ownerType + ".metafields_updated", ResourceType: ownerType, ResourceID: ownerID.String(),
			Metadata: map[string]any{"count": len(in)}}); err != nil {
			return err
		}
		if ownerType == "product" || ownerType == "collection" {
			return s.events.Emit(ctx, tx, ownerType+".updated", outbox.Resource{Type: ownerType, ID: ownerID.String()}, nil)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.Metafields(ctx, ownerType, ownerID)
}

func itoa(i int) string { return strconv.Itoa(i) }

// WriteMetafields sets an owner's metafields inside the caller's
// transaction: resources take them inline on create and update. prefix names
// the field in errors ("metafields", "variants[0].metafields"). The caller
// checked its permission and that the owner exists.
func (s *Service) WriteMetafields(ctx context.Context, tx db.TenantTx, ownerType string, ownerID uuid.UUID, in []MetafieldInput, prefix string) error {
	return s.writeMetafields(ctx, tx, catalogdb.New(tx), ownerType, ownerID, in, prefix)
}

func (s *Service) writeMetafields(ctx context.Context, tx db.TenantTx, q *catalogdb.Queries, ownerType string, ownerID uuid.UUID, in []MetafieldInput, prefix string) error {
	if len(in) > 100 {
		return fieldErr(prefix, "too_many", "Send at most 100 metafields.")
	}
	for i, m := range in {
		field := func(f string) string { return prefix + "[" + itoa(i) + "]." + f }
		if !namespaceRe.MatchString(m.Namespace) || !keyRe.MatchString(m.Key) {
			return fieldErr(field("key"), "invalid", "Invalid namespace or key.")
		}
		if len(m.Value) == 0 || string(m.Value) == "null" {
			if _, err := q.DeleteMetafield(ctx, catalogdb.DeleteMetafieldParams{OwnerType: ownerType, OwnerID: ownerID, Namespace: m.Namespace, Key: m.Key}); err != nil {
				return err
			}
			continue
		}
		typ, val := m.Type, Validations{}
		def, err := q.DefinitionFor(ctx, catalogdb.DefinitionForParams{OwnerType: ownerType, Namespace: m.Namespace, Key: m.Key})
		switch {
		case err == nil:
			typ = def.Type
			_ = json.Unmarshal(def.Validations, &val)
		case errors.Is(err, pgx.ErrNoRows):
			if !ValidType(typ) {
				return fieldErr(field("type"), "invalid", "Choose a valid type.")
			}
		default:
			return err
		}
		norm, err := validateValue(ctx, typ, val, m.Value, checkRefs(tx))
		if err != nil {
			return fieldErr(field("value"), "invalid", capitalize(err.Error())+".")
		}
		if _, err := q.UpsertMetafield(ctx, catalogdb.UpsertMetafieldParams{StoreID: tx.StoreID(), ID: ids.New(), OwnerType: ownerType,
			OwnerID: ownerID, Namespace: m.Namespace, Key: m.Key, Type: typ, Value: norm}); err != nil {
			return err
		}
	}
	return nil
}

// MoveOwnerMetafields moves metafields between owners of one type (customer
// merge). A key both owners have keeps the target's value unless it is in
// preferSource ("namespace.key").
func (s *Service) MoveOwnerMetafields(ctx context.Context, tx db.TenantTx, ownerType string, from, to uuid.UUID, preferSource []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM metafields t USING metafields f
		WHERE t.owner_type = $1 AND t.owner_id = $2 AND f.owner_type = $1 AND f.owner_id = $3
		  AND f.namespace = t.namespace AND f.key = t.key AND (t.namespace || '.' || t.key) = ANY($4::text[])`,
		ownerType, to, from, preferSource); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE metafields f SET owner_id = $2
		WHERE f.owner_type = $1 AND f.owner_id = $3
		  AND NOT EXISTS (SELECT 1 FROM metafields t WHERE t.owner_type = $1 AND t.owner_id = $2 AND t.namespace = f.namespace AND t.key = f.key)`,
		ownerType, to, from); err != nil {
		return err
	}
	return s.DeleteOwnerMetafields(ctx, tx, ownerType, from)
}

// DeleteOwnerMetafields removes every metafield of an owner (erasure).
func (s *Service) DeleteOwnerMetafields(ctx context.Context, tx db.TenantTx, ownerType string, owner uuid.UUID) error {
	_, err := tx.Exec(ctx, "DELETE FROM metafields WHERE owner_type = $1 AND owner_id = $2", ownerType, owner)
	return err
}

// OwnerMetafieldValues returns "namespace.key" -> value for an owner, inside
// tx (merge previews, data exports). No permission check: callers check.
func (s *Service) OwnerMetafieldValues(ctx context.Context, tx db.TenantTx, ownerType string, owner uuid.UUID) (map[string]json.RawMessage, error) {
	rows, err := tx.Query(ctx, "SELECT namespace || '.' || key, value FROM metafields WHERE owner_type = $1 AND owner_id = $2 ORDER BY 1", ownerType, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var k string
		var v []byte
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}
