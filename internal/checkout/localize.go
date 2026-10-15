package checkout

import (
	"context"
	"fmt"
	"strings"

	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// localizeView shows the checkout in the buyer's language (specs 28 §2):
// product and option names, shipping rate names and payment instructions
// from Translate. Orders keep the store's primary-language titles.
func localizeView(ctx context.Context, tx db.TenantTx, v *View) {
	sc, _ := tenancy.FromContext(ctx)
	locale := strings.ToLower(v.Locale)
	if locale == "" {
		locale = strings.ToLower(sc.PrimaryLocale)
	}
	platformTitles(locale, v)
	if locale == "" || locale == strings.ToLower(sc.PrimaryLocale) {
		return
	}
	var products []string
	for _, l := range v.Pricing.Lines {
		products = append(products, l.ProductID.String())
	}
	trs, err := localize.Lookup(ctx, tx, "product", locale, products)
	if err != nil {
		return
	}
	for i := range v.Pricing.Lines {
		l := &v.Pricing.Lines[i]
		t := trs[l.ProductID.String()]
		if t == nil {
			continue
		}
		if s := t["title"]; s != "" {
			l.ProductTitle = s
		}
		if l.VariantTitle != "" && l.VariantTitle != "Default Title" {
			parts := strings.Split(l.VariantTitle, " / ")
			for j, p := range parts {
				for pos := 1; pos <= 3; pos++ {
					if s := t[fmt.Sprintf("option%d.value:%s", pos, p)]; s != "" {
						parts[j] = s
						break
					}
				}
			}
			l.VariantTitle = strings.Join(parts, " / ")
		}
	}
	// Shipping rates: a single-rate option takes that rate's translated name.
	rateName := func(o *OptionView) {
		if len(o.RateIDs) != 1 {
			return
		}
		got, err := localize.Lookup(ctx, tx, "shipping_rate", locale, []string{o.RateIDs[0].String()})
		if err != nil {
			return
		}
		if t := got[o.RateIDs[0].String()]; t != nil {
			if s := t["name"]; s != "" {
				o.Title = s
			}
			if s := t["description"]; s != "" {
				o.Description = s
			}
		}
	}
	for i := range v.ShippingOptions {
		rateName(&v.ShippingOptions[i])
		if v.Pricing.Shipping != nil && v.Pricing.Shipping.Handle == v.ShippingOptions[i].Handle {
			v.Pricing.Shipping.Title = v.ShippingOptions[i].Title
		}
	}
	if got, err := localize.Lookup(ctx, tx, "payment_method", locale, []string{"cod"}); err == nil && got["cod"] != nil {
		for i := range v.PaymentMethods {
			if v.PaymentMethods[i].Kind == "cod" && got["cod"]["instructions"] != "" {
				v.PaymentMethods[i].Description = got["cod"]["instructions"]
			}
		}
	}
}

// The platform's own payment method names, in the checkout's language.
var platformPaymentKeys = map[string]string{
	"Cash on Delivery (COD)":  "payment.cod",
	"Credit / debit card":     "payment.card",
	"Cash on delivery fee":    "payment.cod_fee",
	"Bank transfer":           "payment.bank_transfer",
	"Pay later with PayLater": "payment.paylater",
	"Pay later with Tabby":    "payment.tabby",
	"Pay later with Tamara":   "payment.tamara",
	"Split your purchase into 4 interest-free payments. You'll be redirected to Tabby.":  "payment.tabby_desc",
	"Split your purchase into interest-free payments. You'll be redirected to Tamara.":   "payment.tamara_desc",
	"Split your purchase into interest-free payments. You'll be redirected to PayLater.": "payment.paylater_desc",
}

func platformTitles(locale string, v *View) {
	tr := func(s string) string {
		if k, ok := platformPaymentKeys[s]; ok {
			return msgs.T(locale, k)
		}
		// "You'll be redirected to SkipCash to pay securely."
		if name, ok := strings.CutPrefix(s, "You'll be redirected to "); ok {
			if name, ok = strings.CutSuffix(name, " to pay securely."); ok {
				return msgs.T(locale, "payment.redirect", "name", name)
			}
		}
		return s
	}
	for i := range v.PaymentMethods {
		v.PaymentMethods[i].Title = tr(v.PaymentMethods[i].Title)
		v.PaymentMethods[i].Description = tr(v.PaymentMethods[i].Description)
		v.PaymentMethods[i].FeeTitle = tr(v.PaymentMethods[i].FeeTitle)
	}
	v.Pricing.PaymentFeeTitle = tr(v.Pricing.PaymentFeeTitle)
}
