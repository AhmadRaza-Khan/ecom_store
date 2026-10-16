package content

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
)

func outboxRes(typ, id string) outbox.Resource { return outbox.Resource{Type: typ, ID: id} }

// Preferences is Online Store > Preferences (specs 21 §6).
type Preferences struct {
	HomeTitle         string     `json:"home_title"`
	HomeDescription   string     `json:"home_description"`
	ShareImageAssetID *uuid.UUID `json:"share_image_asset_id"`
	ShareImageURL     string     `json:"share_image_url,omitempty"`
	PasswordEnabled   bool       `json:"password_enabled"`
	PasswordSet       bool       `json:"password_set"`
	PasswordMessage   string     `json:"password_message"`
	SpamProtection    bool       `json:"spam_protection"`
	BlockedCountries  []string   `json:"blocked_countries"`
	// VerificationTags prove ownership to search engines and platforms
	// (Google Search Console, Bing, Meta, Pinterest): their meta tag content.
	VerificationTags map[string]string `json:"verification_tags"`
	Launched         bool              `json:"launched"`
	Version          int               `json:"version"`
}

type PreferencesInput struct {
	Version           int        `json:"version"`
	HomeTitle         string     `json:"home_title"`
	HomeDescription   string     `json:"home_description"`
	ShareImageAssetID *uuid.UUID `json:"share_image_asset_id"`
	PasswordEnabled   bool       `json:"password_enabled"`
	// Password: "" keeps the current one.
	Password         string   `json:"password"`
	PasswordMessage  string   `json:"password_message"`
	SpamProtection   bool     `json:"spam_protection"`
	BlockedCountries []string `json:"blocked_countries"`
	// VerificationTags: nil keeps the current ones.
	VerificationTags map[string]string `json:"verification_tags"`
}

// VerificationProviders are the meta tags a store can add, by the name
// each platform's tag uses.
var VerificationProviders = map[string]string{
	"google":    "google-site-verification",
	"bing":      "msvalidate.01",
	"meta":      "facebook-domain-verification",
	"pinterest": "p:domain_verify",
	"yandex":    "yandex-verification",
	"tiktok":    "tiktok-developers-site-verification",
}

var verificationRe = regexp.MustCompile(`^[A-Za-z0-9_\-.=+/:]{4,200}$`)

// cleanVerification takes a pasted value or the whole <meta> tag.
func cleanVerification(in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range in {
		if _, ok := VerificationProviders[k]; !ok {
			return nil, fieldErr("verification_tags", "invalid", "Unknown verification provider.")
		}
		v = strings.TrimSpace(v)
		if m := metaContentRe.FindStringSubmatch(v); m != nil {
			v = m[1]
		}
		if v == "" {
			continue
		}
		if !verificationRe.MatchString(v) {
			return nil, fieldErr("verification_tags."+k, "invalid", "Paste the content value of the meta tag.")
		}
		out[k] = v
	}
	return out, nil
}

var metaContentRe = regexp.MustCompile(`content\s*=\s*["']([^"']*)["']`)

var countryRe = regexp.MustCompile(`^[A-Z]{2}$`)

func ensurePrefs(ctx context.Context, tx db.TenantTx) error {
	_, err := tx.Exec(ctx, `INSERT INTO online_store_prefs (store_id) VALUES ($1) ON CONFLICT DO NOTHING`, tx.StoreID())
	return err
}

func (s *Service) readPrefs(ctx context.Context, tx db.TenantTx) (Preferences, error) {
	if err := ensurePrefs(ctx, tx); err != nil {
		return Preferences{}, err
	}
	var p Preferences
	var hash *string
	err := tx.QueryRow(ctx, `SELECT p.home_title, p.home_description, p.share_image_asset_id, p.password_message, p.spam_protection,
		p.blocked_countries, p.version, coalesce(ss.password_protected, true), ss.storefront_password_hash, p.verification_tags
		FROM online_store_prefs p LEFT JOIN store_settings ss ON ss.store_id = p.store_id`).
		Scan(&p.HomeTitle, &p.HomeDescription, &p.ShareImageAssetID, &p.PasswordMessage, &p.SpamProtection, &p.BlockedCountries, &p.Version,
			&p.PasswordEnabled, &hash, &p.VerificationTags)
	if p.VerificationTags == nil {
		p.VerificationTags = map[string]string{}
	}
	p.PasswordSet = hash != nil && *hash != ""
	if p.BlockedCountries == nil {
		p.BlockedCountries = []string{}
	}
	if err == nil && p.ShareImageAssetID != nil {
		p.ShareImageURL, _ = s.assetOK(ctx, tx, *p.ShareImageAssetID)
	}
	return p, err
}

func (s *Service) Preferences(ctx context.Context) (Preferences, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Preferences{}, err
	}
	var p Preferences
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		p, err = s.readPrefs(ctx, tx)
		return err
	})
	return p, err
}

// UpdatePreferences saves preferences; the storefront password lives on
// store settings (launch turns it off).
func (s *Service) UpdatePreferences(ctx context.Context, in PreferencesInput) (Preferences, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Preferences{}, err
	}
	in.HomeTitle, in.HomeDescription = clean(in.HomeTitle, 70), clean(in.HomeDescription, 320)
	in.PasswordMessage = strings.TrimSpace(in.PasswordMessage)
	if utf8.RuneCountInString(in.PasswordMessage) > 1000 {
		return Preferences{}, fieldErr("password_message", "too_long", "Keep the message under 1,000 characters.")
	}
	var countries []string
	for _, c := range in.BlockedCountries {
		c = strings.ToUpper(strings.TrimSpace(c))
		if !countryRe.MatchString(c) {
			return Preferences{}, fieldErr("blocked_countries", "invalid", "Use two-letter country codes.")
		}
		countries = append(countries, c)
	}
	if countries == nil {
		countries = []string{}
	}
	var tags map[string]string
	if in.VerificationTags != nil {
		var err error
		if tags, err = cleanVerification(in.VerificationTags); err != nil {
			return Preferences{}, err
		}
	}
	if in.Password != "" && (utf8.RuneCountInString(in.Password) < 4 || len(in.Password) > 100) {
		return Preferences{}, fieldErr("password", "invalid", "Use 4 to 100 characters.")
	}
	var p Preferences
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := s.readPrefs(ctx, tx)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrVersionConflict
		}
		if in.PasswordEnabled && !cur.PasswordSet && in.Password == "" {
			return fieldErr("password", "required", "Set a password visitors enter to see the store.")
		}
		if tags == nil {
			tags = cur.VerificationTags
		}
		if in.ShareImageAssetID != nil {
			if _, ok := s.assetOK(ctx, tx, *in.ShareImageAssetID); !ok {
				return fieldErr("share_image_asset_id", "invalid", "Choose an image from your files.")
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE online_store_prefs SET home_title = $1, home_description = $2, share_image_asset_id = $3,
			password_message = $4, spam_protection = $5, blocked_countries = $6, verification_tags = $7, version = version + 1`, in.HomeTitle, in.HomeDescription,
			in.ShareImageAssetID, in.PasswordMessage, in.SpamProtection, countries, tags); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO store_settings (store_id) VALUES ($1) ON CONFLICT DO NOTHING`, tx.StoreID()); err != nil {
			return err
		}
		if in.Password != "" {
			if _, err := tx.Exec(ctx, `UPDATE store_settings SET storefront_password_hash = $1`, s.hasher.Hash(in.Password)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE store_settings SET password_protected = $1`, in.PasswordEnabled); err != nil {
			return err
		}
		if p, err = s.readPrefs(ctx, tx); err != nil {
			return err
		}
		meta := map[string]any{"password_enabled": in.PasswordEnabled, "password_changed": in.Password != "", "blocked_countries": countries}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "online_store.preferences_updated", ResourceType: "store", Metadata: meta}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "store.preferences_updated", outboxRes("store", tx.StoreID().String()), nil)
	})
	if err == nil {
		// Password on/off changes what every visitor sees: purge now, not
		// when the worker gets to the event.
		_ = cache.ForStore(current(ctx).ID).BumpEpoch(ctx, s.rc)
	}
	return p, err
}

// StorefrontPrefs is what the renderer needs.
type StorefrontPrefs struct {
	HomeTitle, HomeDescription string
	ShareImageAssetID          *uuid.UUID
	PasswordMessage            string
	SpamProtection             bool
	BlockedCountries           []string
	VerificationTags           map[string]string
}

func LoadStorefrontPrefs(ctx context.Context, tx db.TenantTx) StorefrontPrefs {
	p := StorefrontPrefs{SpamProtection: true}
	_ = tx.QueryRow(ctx, `SELECT home_title, home_description, share_image_asset_id, password_message, spam_protection, blocked_countries, verification_tags
		FROM online_store_prefs`).Scan(&p.HomeTitle, &p.HomeDescription, &p.ShareImageAssetID, &p.PasswordMessage, &p.SpamProtection, &p.BlockedCountries,
		&p.VerificationTags)
	return p
}
