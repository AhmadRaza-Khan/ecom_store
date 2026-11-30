package loyalty

import (
	"context"
	"encoding/json"
	"html/template"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// The storefront (specs-v2/50 §3, 18): Liquid's loyalty (the program for
// "earn X points" messages) and customer.loyalty, and the rewards button
// (a small web component, no external script).

// Liquid is render.Loyalty.
func (s *Service) Liquid(ctx context.Context, tx db.TenantTx, customer *uuid.UUID, lang string) (map[string]any, map[string]any, string) {
	p, err := programIn(ctx, tx)
	if err != nil || !p.Enabled {
		return nil, nil, ""
	}
	cur := current(ctx).Currency
	global := map[string]any{"enabled": true, "name": p.Name, "points_name": p.pointsName(lang), "points_per_unit": p.Earn.PointsPerUnit,
		"unit": unitOf(cur), "url": "/account/rewards"}
	var cust map[string]any
	points := int64(-1)
	if customer != nil {
		if a, err := accountIn(ctx, tx, *customer, false); err == nil {
			points = a.Available
			cust = map[string]any{"points": a.Available, "pending": a.Pending, "tier": a.Tier, "referral_code": a.ReferralCode}
			if t, ok := p.tierOf(a.Tier); ok {
				cust["tier_name"] = t.Name
			}
		}
	}
	head := ""
	if p.Launcher.Enabled {
		head = launcher(p, lang, points)
	}
	return global, cust, head
}

func launcher(p Program, lang string, points int64) string {
	label := p.Name
	if points >= 0 {
		label = itoa(points) + " " + p.pointsName(lang)
	}
	side := "right"
	if (p.Launcher.Position == "start") != strings.HasPrefix(lang, "ar") {
		side = "left"
	}
	cfg, _ := json.Marshal(map[string]any{"label": label, "side": side, "href": "/account/rewards"})
	// The button is a custom element in a shadow root: the theme's CSS can't
	// break it and it can't leak into the theme.
	return `<script>(function(){var c;try{c=JSON.parse("` + template.JSEscapeString(string(cfg)) + `")}catch(e){return}
if(customElements.get("sooquna-rewards"))return;customElements.define("sooquna-rewards",class extends HTMLElement{connectedCallback(){
var r=this.attachShadow({mode:"open"}),a=document.createElement("a");a.href=c.href;a.textContent="\u2605 "+c.label;
var s=document.createElement("style");s.textContent=":host{position:fixed;bottom:20px;"+c.side+":20px;z-index:2147483000}a{display:inline-block;padding:10px 16px;border-radius:999px;background:var(--rewards-bg,#111);color:var(--rewards-fg,#fff);font:600 14px/1.2 system-ui,sans-serif;text-decoration:none;box-shadow:0 4px 14px rgba(0,0,0,.18)}";
r.append(s,a)}});document.addEventListener("DOMContentLoaded",function(){document.body.appendChild(document.createElement("sooquna-rewards"))})})();</script>`
}
