package render

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Launch previews (specs-v2/57): a staff preview link shows the store as
// it will be when a launch event starts. The event's changes are applied
// in a savepoint of this render's transaction and rolled back once the
// page is rendered: the preview is exactly what the start will do, and no
// one else ever sees it.

type LaunchPreviewer interface {
	ResolveLaunchPreview(ctx context.Context, storeID uuid.UUID, token string) (uuid.UUID, bool)
	ApplyLaunchPreview(ctx context.Context, tx db.TenantTx, eventID uuid.UUID) (string, error)
}

// SetLaunchPreview wires launch previews.
func (r *Renderer) SetLaunchPreview(l LaunchPreviewer) { r.launch = l }

const launchCookie = "sooquna_preview_launch"

// applyLaunch starts the preview when the request carries one.
func (r *Renderer) applyLaunch(ctx context.Context, tx db.TenantTx, req *http.Request, sc tenancy.StoreContext, w http.ResponseWriter, st *state) error {
	if r.launch == nil {
		return nil
	}
	token := ""
	if req.URL.Query().Has("preview_launch") {
		token = req.URL.Query().Get("preview_launch")
		if _, ok := r.launch.ResolveLaunchPreview(ctx, sc.ID, token); ok {
			http.SetCookie(w, &http.Cookie{Name: launchCookie, Value: token, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: 3600})
		} else {
			http.SetCookie(w, &http.Cookie{Name: launchCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
			return nil
		}
	} else if c, err := req.Cookie(launchCookie); err == nil {
		token = c.Value
	}
	if token == "" {
		return nil
	}
	id, ok := r.launch.ResolveLaunchPreview(ctx, sc.ID, token)
	if !ok {
		return nil
	}
	sp, err := tx.PgxTx().Begin(ctx)
	if err != nil {
		return err
	}
	name, err := r.launch.ApplyLaunchPreview(ctx, tx, id)
	if err != nil {
		_ = sp.Rollback(ctx)
		r.log.WarnContext(ctx, "launch preview", "event_id", id, "error", err)
		return nil
	}
	st.launchSP, st.launchName, st.preview = sp, name, true
	return nil
}

// close undoes a launch preview's changes (before the render's
// transaction commits).
func (st *state) close(ctx context.Context) {
	if st == nil || st.launchSP == nil {
		return
	}
	_ = st.launchSP.Rollback(context.WithoutCancel(ctx))
	st.launchSP = nil
}

func previewLabel(st *state) string {
	if st.launchName != "" {
		return `<span>Previewing launch <strong>` + esc(st.launchName) + `</strong> as it will be at its start</span>`
	}
	return `<span>Previewing <strong>` + esc(st.c.name) + `</strong>` + map[bool]string{true: "", false: " (not live)"}[st.role == "main"] + `</span>`
}
