package store

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/store/storedb"
)

// GuideItem is one setup-guide task (specs 06 §4). Completion is computed from
// data, never ticked by hand. Modules that own the data register the check;
// until then the item shows as "coming soon".
type GuideItem struct {
	Key   string
	Path  string // admin route, relative to /store/{handle}
	Check func(ctx context.Context, storeID uuid.UUID) (bool, error)
	// Shows reports whether the item applies to this store now (nil:
	// always); hidden items don't count towards the total.
	Shows func(ctx context.Context, storeID uuid.UUID) (bool, error)
}

// LaunchCheck is a blocking precondition for removing the store password.
type LaunchCheck struct {
	Key   string
	Check func(ctx context.Context, storeID uuid.UUID) (bool, error)
}

var guideOrder = []GuideItem{
	{Key: "add_product", Path: "/products/new"},
	{Key: "customize_theme", Path: "/online-store/themes"},
	{Key: "add_domain", Path: "/online-store/domains"},
	{Key: "setup_payments", Path: "/settings/payments"},
	{Key: "setup_shipping", Path: "/settings/shipping"},
	{Key: "review_policies", Path: "/settings/policies"},
	{Key: "test_order", Path: "/orders"},
	{Key: "launch", Path: "/settings/store-status"},
}

func (s *Service) registerDefaults() {
	s.steps = s.defaultSteps()
	s.guide = append([]GuideItem(nil), guideOrder...)
	for i := range s.guide {
		if s.guide[i].Key == "launch" {
			s.guide[i].Check = func(ctx context.Context, id uuid.UUID) (bool, error) {
				st, err := storedb.New(s.platform).GetStore(ctx, id)
				return st.LaunchedAt != nil, err
			}
		}
	}
	s.launchCk = []LaunchCheck{
		{Key: "email_verified", Check: s.ownerEmailVerified},
		{Key: "store_details", Check: s.detailsComplete},
		// Registered by modules 12 (payments), 14 (shipping), 21 (policies):
		{Key: "payments"}, {Key: "shipping"}, {Key: "policies"},
	}
}

// RegisterGuideCheck attaches a completion check to a setup-guide item.
func (s *Service) RegisterGuideCheck(key string, check func(ctx context.Context, storeID uuid.UUID) (bool, error)) {
	for i := range s.guide {
		if s.guide[i].Key == key {
			s.guide[i].Check = check
		}
	}
}

// RegisterGuideItem adds an item a module owns; first puts it at the top.
func (s *Service) RegisterGuideItem(item GuideItem, first bool) {
	if first {
		s.guide = append([]GuideItem{item}, s.guide...)
		return
	}
	s.guide = append(s.guide, item)
}

// RegisterLaunchCheck attaches a launch precondition (payments, shipping, ...).
func (s *Service) RegisterLaunchCheck(key string, check func(ctx context.Context, storeID uuid.UUID) (bool, error)) {
	for i := range s.launchCk {
		if s.launchCk[i].Key == key {
			s.launchCk[i].Check = check
			return
		}
	}
	s.launchCk = append(s.launchCk, LaunchCheck{Key: key, Check: check})
}

func (s *Service) ownerEmailVerified(ctx context.Context, storeID uuid.UUID) (bool, error) {
	var owner uuid.UUID
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT user_id FROM store_members WHERE kind = 'owner'`).Scan(&owner)
	}); err != nil {
		return false, err
	}
	u, err := s.ids.UserByID(ctx, owner)
	return err == nil && u.EmailVerifiedAt != nil, err
}

func (s *Service) detailsComplete(ctx context.Context, storeID uuid.UUID) (bool, error) {
	set, err := storedb.New(s.platform).GetStoreSettings(ctx, storeID)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(set.LegalName) != "" && set.ContactEmail != nil && *set.ContactEmail != "", nil
}

type GuideView struct {
	Dismissed bool            `json:"dismissed"`
	Completed int             `json:"completed"`
	Total     int             `json:"total"`
	Items     []GuideItemView `json:"items"`
}

type GuideItemView struct {
	Key    string `json:"key"`
	Path   string `json:"path"`
	Status string `json:"status"` // done | todo | coming_soon
}

func (s *Service) SetupGuide(ctx context.Context) (GuideView, error) {
	id := storeID(ctx)
	set, err := storedb.New(s.platform).GetStoreSettings(ctx, id)
	if err != nil {
		return GuideView{}, wrap(err)
	}
	out := GuideView{Dismissed: set.SetupGuideDismissed}
	for _, item := range s.guide {
		if item.Shows != nil {
			if shows, err := item.Shows(ctx, id); err != nil {
				return GuideView{}, wrap(err)
			} else if !shows {
				continue
			}
		}
		out.Total++
		v := GuideItemView{Key: item.Key, Path: item.Path, Status: "coming_soon"}
		if item.Check != nil {
			ok, err := item.Check(ctx, id)
			if err != nil {
				return GuideView{}, wrap(err)
			}
			v.Status = "todo"
			if ok {
				v.Status = "done"
				out.Completed++
			}
		}
		out.Items = append(out.Items, v)
	}
	return out, nil
}

func (s *Service) DismissGuide(ctx context.Context, dismissed bool) error {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return err
	}
	id := storeID(ctx)
	return s.tdb.WithStore(ctx, id, func(tx db.TenantTx) error {
		if err := storedb.New(tx).DismissSetupGuide(ctx, storedb.DismissSetupGuideParams{StoreID: id, SetupGuideDismissed: dismissed}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "store.setup_guide_dismissed", ResourceType: "store", ResourceID: id.String(),
			Metadata: map[string]any{"dismissed": dismissed}})
	})
}

type Readiness struct {
	Ready    bool     `json:"ready"`
	Blockers []string `json:"blockers"` // stable keys; the UI explains each
}

func (s *Service) LaunchReadiness(ctx context.Context) (Readiness, error) {
	id := storeID(ctx)
	st, err := storedb.New(s.platform).GetStore(ctx, id)
	if err != nil {
		return Readiness{}, wrap(err)
	}
	out := Readiness{Blockers: []string{}}
	if st.IsDevelopment {
		out.Blockers = append(out.Blockers, "development_store") // launches after transfer (05)
	}
	if st.LaunchedAt != nil {
		out.Blockers = append(out.Blockers, "already_launched")
	}
	if st.Status == storedb.StoreStatusTrial && !s.cfg.TrialAllowsLaunch {
		out.Blockers = append(out.Blockers, "plan_required")
	}
	for _, c := range s.launchCk {
		if c.Check == nil {
			out.Blockers = append(out.Blockers, c.Key+"_unavailable")
			continue
		}
		ok, err := c.Check(ctx, id)
		if err != nil {
			return Readiness{}, wrap(err)
		}
		if !ok {
			out.Blockers = append(out.Blockers, c.Key)
		}
	}
	out.Ready = len(out.Blockers) == 0
	return out, nil
}

// Launch removes the storefront password once every precondition holds.
func (s *Service) Launch(ctx context.Context) error {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return err
	}
	r, err := s.LaunchReadiness(ctx)
	if err != nil {
		return err
	}
	if !r.Ready {
		return errs.Invalid("launch_blocked", "Finish the remaining setup steps before launching: "+strings.Join(r.Blockers, ", ")+".")
	}
	id := storeID(ctx)
	if err := pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		return storedb.New(tx).MarkStoreLaunched(ctx, id)
	}); err != nil {
		return wrap(err)
	}
	if err := s.tdb.WithStore(ctx, id, func(tx db.TenantTx) error {
		if err := storedb.New(tx).SetPasswordProtected(ctx, storedb.SetPasswordProtectedParams{StoreID: id, PasswordProtected: false}); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "store.launched", ResourceType: "store", ResourceID: id.String()})
	}); err != nil {
		return err
	}
	return s.purgeStorefront(ctx, id)
}

// purgeStorefront drops the store's cached storefront pages (module 17).
func (s *Service) purgeStorefront(ctx context.Context, id uuid.UUID) error {
	if err := cache.ForStore(id).BumpEpoch(ctx, s.rc); err != nil {
		s.log.WarnContext(ctx, "storefront cache purge failed", "error", err)
	}
	return nil
}
