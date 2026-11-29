package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Online store visibility in the caller's transaction, for launch events
// (specs-v2/57): they publish and hide products and collections together
// with the rest of their changes, and put them back at the end.

// ErrResource: neither "product" nor "collection".
var ErrResource = errors.New("catalog: unknown resource")

// OnlineIn returns which of ids are published on the online store now.
func (s *Service) OnlineIn(ctx context.Context, tx db.TenantTx, resource string, ids []uuid.UUID) ([]uuid.UUID, error) {
	var q string
	switch resource {
	case resourceProduct:
		q = `SELECT id FROM products WHERE id = ANY($1) AND deleted_at IS NULL AND published_at IS NOT NULL`
	case resourceCollect:
		q = `SELECT id FROM collections WHERE id = ANY($1) AND published_at IS NOT NULL`
	default:
		return nil, ErrResource
	}
	rows, err := tx.Query(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// SetOnlineIn publishes (or hides) products or collections on the online
// store. Drafts and archived products stay hidden, as everywhere.
func (s *Service) SetOnlineIn(ctx context.Context, tx db.TenantTx, resource string, ids []uuid.UUID, publish bool) error {
	if len(ids) == 0 {
		return nil
	}
	q := catalogdb.New(tx)
	switch resource {
	case resourceProduct:
		if err := s.setPublished(ctx, tx, q, ids, publish); err != nil {
			return err
		}
	case resourceCollect:
		if _, err := tx.Exec(ctx, `UPDATE collections SET published_at = CASE WHEN $2 THEN coalesce(published_at, now()) END, version = version + 1
			WHERE id = ANY($1)`, ids, publish); err != nil {
			return err
		}
		for _, id := range ids {
			var err error
			if publish {
				err = q.SetPublication(ctx, catalogdb.SetPublicationParams{StoreID: tx.StoreID(), ResourceType: resourceCollect, ResourceID: id, Channel: channelOnline})
			} else {
				err = q.RemovePublication(ctx, catalogdb.RemovePublicationParams{ResourceType: resourceCollect, ResourceID: id, Channel: channelOnline})
			}
			if err != nil {
				return err
			}
		}
	default:
		return ErrResource
	}
	topic := "product.updated"
	if resource == resourceCollect {
		topic = "collection.updated"
	}
	for _, id := range ids {
		if err := s.events.Emit(ctx, tx, topic, outbox.Resource{Type: resource, ID: id.String()}, nil); err != nil {
			return err
		}
	}
	return nil
}

// OptionalTime is a time field that can be left out (keep), null (clear)
// or set.
type OptionalTime struct {
	Set  bool
	Time *time.Time
}

func (o *OptionalTime) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.Time = nil
		return nil
	}
	var t time.Time
	if err := json.Unmarshal(b, &t); err != nil {
		return err
	}
	o.Time = &t
	return nil
}

func (o OptionalTime) MarshalJSON() ([]byte, error) { return json.Marshal(o.Time) }

// setUnpublishAt saves when a product leaves the online store.
func setUnpublishAt(ctx context.Context, tx db.TenantTx, id uuid.UUID, publishAt *time.Time, at OptionalTime) error {
	if !at.Set {
		return nil
	}
	if at.Time != nil && publishAt != nil && !at.Time.After(*publishAt) {
		return fieldErr("unpublish_at", "before_publish", "Hide it after it's published.")
	}
	_, err := tx.Exec(ctx, `UPDATE products SET unpublish_at = $2 WHERE id = $1`, id, at.Time)
	return err
}

// unpublishDue hides products whose unpublish_at has passed.
func (s *Service) unpublishDue(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, `SELECT store_id, id FROM products WHERE unpublish_at <= now() AND deleted_at IS NULL LIMIT 1000`)
	if err != nil {
		return err
	}
	type due struct{ store, id uuid.UUID }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		err := r.Scan(&d.store, &d.id)
		return d, err
	})
	if err != nil {
		return err
	}
	for _, d := range list {
		err := s.tdb.WithStore(ctx, d.store, func(tx db.TenantTx) error {
			tag, err := tx.Exec(ctx, `UPDATE products SET unpublish_at = NULL, version = version + 1 WHERE id = $1 AND unpublish_at <= now()`, d.id)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			q := catalogdb.New(tx)
			if err := s.setPublished(ctx, tx, q, []uuid.UUID{d.id}, false); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, audit.Entry{Action: "product.unpublished", ResourceType: resourceProduct, ResourceID: d.id.String(),
				Metadata: map[string]any{"scheduled": true}}); err != nil {
				return err
			}
			return s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: resourceProduct, ID: d.id.String()}, nil)
		})
		if err != nil {
			return err
		}
	}
	return nil
}
