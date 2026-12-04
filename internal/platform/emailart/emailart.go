// Package emailart holds the pictures in emails: Sooquna's logo and a header
// picture for each kind of email. They're transparent PNGs (mail clients
// don't show SVG) drawn as line art on a band of the sender's colour, in
// white for dark colours and ink for light ones. The API serves them at
// /email-art/; emails link there.
package emailart

import (
	"embed"
	"math"
	"net/http"
	"path"
	"strconv"
	"strings"
)

//go:embed img/*.png
var files embed.FS

// Version is in every picture URL: mail clients and Gmail's image proxy keep
// a picture for good, so changed pictures need new URLs. Bump it with them.
const Version = "1"

// Brand is Sooquna's colour, the band behind the pictures in its own emails.
const Brand = "#8A1538"

// Logo is Sooquna's logo file (320x74, shown at 160 wide).
const Logo = "sooquna-logo.png"

// pictures maps each email type (identity and notify templates) to its
// header picture. A type not listed gets none.
var pictures = map[string]string{
	// accounts (package identity)
	"verify_email": "envelope", "change_email_confirm": "envelope", "change_email_notice": "envelope",
	"reset_password": "lock", "password_changed": "lock", "new_device_login": "lock", "token_reuse": "alert", "mfa_changed": "lock",
	"staff_invitation": "team", "org_invitation": "team", "ownership_transfer_request": "key", "ownership_transferred": "key",

	// merchants (package notify)
	"store_welcome": "welcome", "trial_ending": "calendar", "trial_ended": "calendar",
	"collaborator_request": "team", "collaborator_approved": "team", "transfer_request": "key", "transfer_accepted": "key",
	"inventory_low_stock": "stock", "new_order": "bag", "contact_form": "chat", "report_scheduled": "chart",
	"marketing_staff": "team", "campaign_quota": "alert", "webhook_disabled": "alert", "webhook_disabled_developer": "alert",
	"store_takedown": "alert", "store_warning": "alert",
	"billing_payment_succeeded": "card", "billing_apps_bill": "card", "billing_payment_failed": "alert", "billing_payment_reminder": "card",
	"billing_store_frozen": "alert", "billing_store_closed": "alert", "billing_subscription_cancelled": "calendar",

	// buyers (package notify, in the store's name)
	"customer_login_code": "lock", "customer_account_invite": "welcome", "customer_password_reset": "lock",
	"customer_privacy_export": "document", "customer_privacy_erase": "document",
	"order_confirmation": "bag", "order_downloads": "bag", "cod_confirmation": "bag", "order_edited": "bag", "order_action_code": "lock", "invoice_issued": "receipt", "draft_invoice": "receipt",
	"shipping_confirmation": "truck", "shipping_update": "truck", "out_for_delivery": "truck",
	"delivered": "delivered", "ready_for_pickup": "pickup",
	"order_cancelled": "return", "refund_notification": "return", "return_approved": "return", "return_declined": "return",
	"abandoned_checkout": "cart", "abandoned_checkout_discount": "cart",
	"gift_card_created": "gift", "gift_card_received": "gift", "back_in_stock": "stock", "review_request": "star", "review_reward": "gift", "preorder_date_changed": "calendar", "balance_due": "card",
	"store_message":            "envelope", // a workflow's email to the customer (specs-v2/55)
	"loyalty_points_available": "star", "loyalty_tier_upgraded": "star", "loyalty_points_expiring": "calendar",
	"loyalty_referral_reward": "gift", "loyalty_birthday": "gift",
}

// Header is the header picture file for an email type on a band of colour
// band (#rrggbb), or "" for a type without one.
func Header(typ, band string) string {
	p, ok := pictures[typ]
	if !ok {
		return ""
	}
	return p + "-" + Ink(band) + ".png"
}

// Ink is the art that reads on a band colour: "light" (white) on dark
// colours, "dark" on light ones (relative luminance over 0.4).
func Ink(band string) string {
	if len(band) != 7 || band[0] != '#' {
		return "light"
	}
	lum := 0.0
	for i, w := range []float64{0.2126, 0.7152, 0.0722} {
		v, err := strconv.ParseUint(band[1+2*i:3+2*i], 16, 8)
		if err != nil {
			return "light"
		}
		c := float64(v) / 255
		if c <= 0.04045 {
			c /= 12.92
		} else {
			c = math.Pow((c+0.055)/1.055, 2.4)
		}
		lum += w * c
	}
	if lum > 0.4 {
		return "dark"
	}
	return "light"
}

// URL is the public address of a picture file, base being the API's URL.
func URL(base, file string) string {
	if file == "" || base == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + "/email-art/" + file + "?v=" + Version
}

// Handler serves the pictures at /email-art/{file}.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := path.Base(r.URL.Path)
		b, err := files.ReadFile("img/" + name)
		if err != nil || !strings.HasSuffix(name, ".png") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write(b) //nolint:gosec // one of the embedded PNGs, served as image/png
	})
}
