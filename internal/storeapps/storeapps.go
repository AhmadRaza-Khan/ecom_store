// Package storeapps keeps which of Sooquna's own apps a store has installed
// (specs-v2/43, pass 1). It is the shared bottom layer: the features,
// payments and couriers services read and write it in their own store
// transactions, and the appstore package builds the App Store on top.
//
// A store_apps row exists once a store installs or uninstalls an app;
// without one, the owning service's default applies (features on by
// default come pre-installed; payment providers and couriers don't).
package storeapps

import (
	"context"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Explicit is every app the store installed or uninstalled: key -> installed.
func Explicit(ctx context.Context, tx db.TenantTx) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `SELECT key, installed FROM store_apps`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var k string
		var on bool
		if err := rows.Scan(&k, &on); err != nil {
			return nil, err
		}
		out[k] = on
	}
	return out, rows.Err()
}

// Installed reports one app, with def when the store never changed it.
func Installed(ctx context.Context, tx db.TenantTx, key string, def bool) (bool, error) {
	var on bool
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT installed FROM store_apps WHERE key = $1), $2)`, key, def).Scan(&on)
	return on, err
}

// Mark installs or uninstalls an app. It reports whether that changed
// anything (def is the state without a row).
func Mark(ctx context.Context, tx db.TenantTx, key string, installed, def bool) (bool, error) {
	was, err := Installed(ctx, tx, key, def)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO store_apps (store_id, key, installed, installed_at, updated_by)
		VALUES ($1, $2, $3, CASE WHEN $3 THEN now() END, $4)
		ON CONFLICT (store_id, key) DO UPDATE SET installed = $3, updated_by = $4,
		  installed_at = CASE WHEN $3 AND NOT store_apps.installed THEN now() WHEN $3 THEN store_apps.installed_at END`,
		tx.StoreID(), key, installed, actor(ctx)); err != nil {
		return false, err
	}
	return was != installed, nil
}

// Ensure installs an app if it isn't yet and audits that. Installing from
// the App Store goes through here, and so does setting an app up from its
// own page or the API (switching it on, saving its credentials).
func Ensure(ctx context.Context, tx db.TenantTx, key string, def bool) error {
	changed, err := Mark(ctx, tx, key, true, def)
	if err != nil || !changed {
		return err
	}
	return audit.Write(ctx, tx, audit.Entry{Action: "app.installed", ResourceType: "app", ResourceID: key})
}

func actor(ctx context.Context) string {
	a := audit.ActorFrom(ctx)
	if a.Name != "" {
		return a.Name
	}
	return a.ID
}
