package analytics

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/tenancy"
)

func redisZ(score float64, member string) redis.Z { return redis.Z{Score: score, Member: member} }

func tenancyStore(ctx context.Context) (tenancy.StoreContext, bool) { return tenancy.FromContext(ctx) }

// trackerJS is the storefront script (kept under 3 KB minified): the
// customer events bus (Sooquna.analytics.publish/subscribe, as Sooquna's
// standard events), page/product/collection/search views, web vitals,
// and the customer privacy API the banner and pixels use.
const trackerJS = `(()=>{var S=window.Sooquna=window.Sooquna||{},q=[],t,subs={};
function ck(n){var m=document.cookie.match(new RegExp('(?:^|; )'+n+'=([^;]*)'));return m?decodeURIComponent(m[1]):null}
function flush(){if(!q.length)return;var b=JSON.stringify({events:q.splice(0)});try{navigator.sendBeacon('/.sooquna/e',b)||fetch('/.sooquna/e',{method:'POST',body:b,keepalive:true})}catch(e){}}
function send(e){e.path=location.pathname;e.url=location.href;e.page_type=S.page_type||'';e.referrer=document.referrer;q.push(e);clearTimeout(t);t=setTimeout(flush,1000)}
var A=S.analytics={publish:function(n,d,o){d=d||{};var ev={name:n,id:(crypto.randomUUID?crypto.randomUUID():Date.now()+''+Math.random()),timestamp:new Date().toISOString(),data:d,context:{url:location.href,title:document.title,referrer:document.referrer}};
if(!(o&&o.local))send(Object.assign({type:n},d));(subs[n]||[]).concat(subs.all_events||[]).forEach(function(f){try{f(ev)}catch(e){}})},
subscribe:function(n,f){(subs[n]=subs[n]||[]).push(f)}};
var P=S.customerPrivacy={consent:function(){var c=ck('_sooquna_consent');return c===null?null:{analytics:c.indexOf('a1')>=0,marketing:c.indexOf('m1')>=0}},
analyticsProcessingAllowed:function(){var c=P.consent();return c?c.analytics:!S.consent_required},marketingAllowed:function(){var c=P.consent();return c?c.marketing:!S.consent_required},
setTrackingConsent:function(v,cb){document.cookie='_sooquna_consent=a'+(v.analytics?1:0)+'m'+(v.marketing?1:0)+';path=/;max-age=31536000;samesite=lax;secure';S.consent_required=false;document.dispatchEvent(new CustomEvent('sooquna:consent',{detail:v}));cb&&cb()}};
addEventListener('pagehide',flush);document.addEventListener('visibilitychange',function(){document.visibilityState==='hidden'&&flush()});
A.publish('page_viewed');var d=S.event||{};
if(S.page_type==='product'&&d.product_id)A.publish('product_viewed',d);
if(S.page_type==='collection'&&d.collection_id)A.publish('collection_viewed',d);
if(S.page_type==='search'&&d.query)A.publish('search_submitted',d);
if(S.page_type==='cart')A.publish('cart_viewed',d,{local:true});
var of=window.fetch;window.fetch=function(u,o){var p=of.apply(this,arguments);try{var s=typeof u==='string'?u:(u&&u.url)||'';if(/\/cart\/add(\.js)?(\?|$)/.test(s))p.then(function(r){if(r.ok)r.clone().json().then(function(j){(j.items||[j]).forEach(function(i){A.publish('product_added_to_cart',{product_id:String(i.product_id||''),variant_id:String(i.variant_id||i.id||''),quantity:i.quantity,value:i.final_line_price||i.price,currency:S.currency},{local:true})})}).catch(function(){})})}catch(e){}return p};
try{var v={},po=function(ty,cb){try{new PerformanceObserver(function(l){l.getEntries().forEach(cb)}).observe({type:ty,buffered:true})}catch(e){}};
po('largest-contentful-paint',function(e){v.lcp=Math.round(e.startTime)});po('layout-shift',function(e){if(!e.hadRecentInput)v.cls=Math.round(((v.cls||0)+e.value*1000))});
po('event',function(e){v.inp=Math.max(v.inp||0,Math.round(e.duration))});var nv=performance.getEntriesByType('navigation')[0];if(nv)v.ttfb=Math.round(nv.responseStart);
addEventListener('pagehide',function(){if(!v.sent&&(v.lcp||v.ttfb)){v.sent=1;q.push({type:'web_vitals',path:location.pathname,page_type:S.page_type||'',data:{lcp:v.lcp,cls:v.cls,inp:v.inp,ttfb:v.ttfb}});flush()}},{capture:true})}catch(e){}
})();`

// consentJS shows the cookie banner when the store needs it for this
// visitor, and remembers the choice (strictly necessary cookies only until then).
const consentJS = `(()=>{var S=window.Sooquna||{},P=S.customerPrivacy;if(!P||P.consent()||S.consent_banner==='never')return;
function show(){var t=S.consent_text||{},b=document.createElement('div');b.id='sooquna-consent';b.setAttribute('role','dialog');b.setAttribute('aria-live','polite');
b.style.cssText='position:fixed;inset-inline:12px;bottom:12px;z-index:2147483646;max-width:560px;margin-inline:auto;background:#fff;color:#111;border-radius:12px;box-shadow:0 8px 30px rgba(0,0,0,.18);padding:16px 18px;font:14px/1.5 system-ui,sans-serif';
b.innerHTML='<p style="margin:0 0 12px"></p><div style="display:flex;gap:8px;flex-wrap:wrap;justify-content:flex-end"><button type="button" data-d style="padding:8px 14px;border:1px solid #ccc;border-radius:8px;background:#fff;cursor:pointer"></button><button type="button" data-a style="padding:8px 14px;border:0;border-radius:8px;background:#111;color:#fff;cursor:pointer"></button></div>';
b.querySelector('p').textContent=t.message||'';b.querySelector('[data-d]').textContent=t.decline||'Decline';b.querySelector('[data-a]').textContent=t.accept||'Accept';
b.querySelector('[data-a]').onclick=function(){P.setTrackingConsent({analytics:true,marketing:true});b.remove()};
b.querySelector('[data-d]').onclick=function(){P.setTrackingConsent({analytics:false,marketing:false});b.remove()};document.body.appendChild(b)}
if(S.consent_banner==='always'){S.consent_required=true;show();return}
fetch('/browsing_context_suggestions.json').then(function(r){return r.json()}).then(function(j){var c=((j.detected_values||{}).country||{}).handle;
if(c&&(S.consent_regions||[]).indexOf(c)>=0){S.consent_required=true;show()}}).catch(function(){})})();`

// pixelsJS loads the store's pixels (by id) once consent allows, maps the
// standard events to each provider, and runs custom pixels in a strict
// sandbox (no access to the page) that receives the events by message.
const pixelsJS = `(()=>{var S=window.Sooquna||{},A=S.analytics,P=S.customerPrivacy,cfg=S.pixels||{},done=false;if(!A)return;
function load(src){var s=document.createElement('script');s.async=true;s.src=src;document.head.appendChild(s)}
function start(){if(done)return;if(P&&!P.marketingAllowed())return;done=true;var cur=S.currency;
if(cfg.ga4||cfg.google_ads){window.dataLayer=window.dataLayer||[];window.gtag=function(){dataLayer.push(arguments)};gtag('js',new Date());load('https://www.googletagmanager.com/gtag/js?id='+(cfg.ga4||cfg.google_ads));
if(cfg.ga4)gtag('config',cfg.ga4);if(cfg.google_ads)gtag('config',cfg.google_ads)}
if(cfg.meta){!function(f,b,e,v,n){if(f.fbq)return;n=f.fbq=function(){n.callMethod?n.callMethod.apply(n,arguments):n.queue.push(arguments)};if(!f._fbq)f._fbq=n;n.push=n;n.loaded=!0;n.version='2.0';n.queue=[];load(v)}(window,document,'script','https://connect.facebook.net/en_US/fbevents.js');fbq('init',cfg.meta)}
if(cfg.tiktok){!function(w,t){var ttq=w[t]=w[t]||[];ttq.methods=['page','track','identify'];ttq.setAndDefer=function(o,m){o[m]=function(){o.push([m].concat([].slice.call(arguments,0)))}};ttq.methods.forEach(function(m){ttq.setAndDefer(ttq,m)});load('https://analytics.tiktok.com/i18n/pixel/events.js?sdkid='+cfg.tiktok+'&lib='+t)}(window,'ttq')}
if(cfg.snapchat){(function(e,t,n){if(e.snaptr)return;var a=e.snaptr=function(){a.handleRequest?a.handleRequest.apply(a,arguments):a.queue.push(arguments)};a.queue=[];load('https://sc-static.net/scevent.min.js')})(window,document);snaptr('init',cfg.snapchat)}
var map={page_viewed:['page_view','PageView','Pageview','PAGE_VIEW'],product_viewed:['view_item','ViewContent','ViewContent','VIEW_CONTENT'],search_submitted:['search','Search','Search','SEARCH'],
product_added_to_cart:['add_to_cart','AddToCart','AddToCart','ADD_CART'],checkout_started:['begin_checkout','InitiateCheckout','InitiateCheckout','START_CHECKOUT'],
checkout_completed:['purchase','Purchase','CompletePayment','PURCHASE']};
A.subscribe('all_events',function(ev){var m=map[ev.name];if(!m)return;var d=ev.data||{},val=(d.value||0)/(d.decimals||100),id=d.order_id||ev.id;
if(window.gtag&&cfg.ga4)gtag('event',m[0],{value:val,currency:cur,transaction_id:d.order_id,items:d.product_id?[{item_id:d.product_id}]:undefined});
if(window.gtag&&cfg.google_ads&&ev.name==='checkout_completed'&&cfg.google_ads_label)gtag('event','conversion',{send_to:cfg.google_ads+'/'+cfg.google_ads_label,value:val,currency:cur,transaction_id:d.order_id});
if(window.fbq&&cfg.meta)fbq(ev.name==='page_viewed'?'track':'track',m[1],{value:val,currency:cur,content_ids:d.product_id?[d.product_id]:undefined,content_type:'product'},{eventID:id});
if(window.ttq&&cfg.tiktok)ev.name==='page_viewed'?ttq.page():ttq.track(m[2],{value:val,currency:cur,content_id:d.product_id},{event_id:id});
if(window.snaptr&&cfg.snapchat)snaptr('track',m[3],{price:val,currency:cur,item_ids:d.product_id?[d.product_id]:undefined,client_dedup_id:id})});
A.publish('page_viewed',{},{local:true});if(S.event&&S.event.product_id&&S.page_type==='product')A.publish('product_viewed',S.event,{local:true})}
if(cfg.custom&&cfg.custom.length){var f=document.createElement('iframe');f.setAttribute('sandbox','allow-scripts');f.style.display='none';f.src='/.sooquna/sandbox?pixels='+cfg.custom_key;document.body.appendChild(f);
A.subscribe('all_events',function(ev){var c={analytics:!P||P.analyticsProcessingAllowed(),marketing:!P||P.marketingAllowed()};if(c.analytics||c.marketing)try{f.contentWindow.postMessage({sooquna:ev,consent:c},'*')}catch(e){}})}
start();document.addEventListener('sooquna:consent',start)})();`

// sandboxHTML hosts custom pixels and apps' pixels: an opaque-origin frame
// (no cookies, no DOM of the store) where each pixel subscribes to events.
// A pixel gets events only with the consent it needs (analytics,
// marketing) as the page tells it.
const sandboxHTML = `<!doctype html><meta charset="utf-8"><script>
var pixels=[];function pixel(req){var subs={};pixels.push({req:req,subs:subs});return{subscribe:function(n,f){(subs[n]=subs[n]||[]).push(f)}}}
addEventListener('message',function(m){var d=m.data||{},ev=d.sooquna,c=d.consent;if(!ev)return;pixels.forEach(function(p){
if(c&&((p.req.a&&!c.analytics)||(p.req.m&&!c.marketing)))return;
(p.subs[ev.name]||[]).concat(p.subs.all_events||[]).forEach(function(f){try{f(ev)}catch(e){console.error(e)}})})});
</script>`

// AppPixel is an app's pixel a store has on (apps): its code, settings and
// the consent it needs. Key changes when any of them do.
type AppPixel struct {
	Key       string
	App       string
	Code      string
	Settings  map[string]any
	Analytics bool
	Marketing bool
}

// SetAppPixels connects apps' pixels.
func (s *Service) SetAppPixels(fn func(ctx context.Context, tx db.TenantTx) ([]AppPixel, error)) {
	s.appPixels = fn
}

// PurgePixels drops a store's cached pixel list (its app pixels changed).
func (s *Service) PurgePixels(ctx context.Context, storeID uuid.UUID) { s.purgePixels(ctx, storeID) }

func (s *Service) storeAppPixels(ctx context.Context, tx db.TenantTx) []AppPixel {
	if s.appPixels == nil {
		return nil
	}
	list, err := s.appPixels(ctx, tx)
	if err != nil {
		s.log.WarnContext(ctx, "app pixels", "error", err)
		return nil
	}
	return list
}

func pixelReq(analytics, marketing bool) string {
	if !analytics && !marketing {
		analytics = true // a pixel that names no purpose is analytics
	}
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	return "{a:" + b(analytics) + ",m:" + b(marketing) + "}"
}

// CheckoutPixels is the sandbox checkout pages feed (checkout.Pixels):
// its key ("" when the store has no custom or app pixels) and the store's
// consent banner mode.
func (s *Service) CheckoutPixels(ctx context.Context, tx db.TenantTx) (key, consent string, err error) {
	pixels, err := s.clientPixels(ctx, tx)
	if err != nil || pixels == nil {
		return "", "", err
	}
	key, _ = pixels["custom_key"].(string)
	if key == "" {
		return "", "", nil
	}
	st, err := loadSettings(ctx, tx)
	if err != nil {
		return "", "", err
	}
	return key, st.ConsentBanner, nil
}

// StorefrontRoutes mounts the collector and the scripts on the store domain.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Post("/.sooquna/e", s.httpCollect)
	r.Get("/.sooquna/a.js", script(trackerJS))
	r.Get("/.sooquna/consent.js", script(consentJS))
	r.Get("/.sooquna/pixels.js", script(pixelsJS))
	r.Get("/.sooquna/sandbox", s.httpSandbox)
}

var scriptVersion = func() string {
	h := sha256.Sum256([]byte(trackerJS + consentJS + pixelsJS))
	return hex.EncodeToString(h[:6])
}()

func script(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write([]byte(body))
	}
}

// httpSandbox serves custom pixel code inside the sandbox frame.
func (s *Service) httpSandbox(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var code strings.Builder
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT code, analytics, marketing FROM custom_pixels WHERE enabled ORDER BY created_at`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c string
			var a, m bool
			if rows.Scan(&c, &a, &m) == nil {
				code.WriteString("\ntry{(function(analytics){" + strings.ReplaceAll(c, "</script", `<\/script`) + "\n})(pixel(" + pixelReq(a, m) +
					"))}catch(e){console.error(e)}")
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// Apps' pixels, each with its settings and the store it runs in.
		for _, p := range s.storeAppPixels(ctx, tx) {
			settings, _ := json.Marshal(p.Settings)
			init, _ := json.Marshal(map[string]any{"shop": tx.StoreID(), "app": p.App})
			code.WriteString("\ntry{(function(analytics,settings,init){" + strings.ReplaceAll(p.Code, "</script", `<\/script`) + "\n})(pixel(" +
				pixelReq(p.Analytics, p.Marketing) + ")," + safeJSON(settings) + "," + safeJSON(init) + ")}catch(e){console.error(e)}")
		}
		return nil
	})
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "public, max-age=300")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline' https:; img-src https: data:; connect-src https:; frame-ancestors 'self'")
	_, _ = w.Write([]byte(sandboxHTML + "<script>" + code.String() + "\n</script>"))
}

// HeadTags is what content_for_header adds for analytics: the config the
// scripts read (page type and the page's product, collection or search,
// consent mode, pixel ids) and the scripts. Design mode adds nothing.
func (s *Service) HeadTags(ctx context.Context, tx db.TenantTx, pageType string, event map[string]any, lang string) template.HTML {
	if s == nil {
		return ""
	}
	cfg := map[string]any{"consent_banner": "regions", "event": event, "consent_regions": regionList()}
	if st, err := loadSettings(ctx, tx); err == nil {
		cfg["consent_banner"] = st.ConsentBanner
		cfg["consent_required"] = st.ConsentBanner == "always"
	}
	cfg["consent_text"] = consentText(lang)
	pixels, err := s.clientPixels(ctx, tx)
	if err != nil {
		s.log.WarnContext(ctx, "pixels", "error", err)
	}
	cfg["pixels"] = pixels
	raw, _ := json.Marshal(cfg)
	var b strings.Builder
	b.WriteString(`<script>Object.assign(window.Sooquna=window.Sooquna||{},` + safeJSON(raw) + `);</script>`)
	b.WriteString(`<script src="/.sooquna/a.js?v=` + scriptVersion + `" defer></script>`)
	if cfg["consent_banner"] != "never" {
		b.WriteString(`<script src="/.sooquna/consent.js?v=` + scriptVersion + `" defer></script>`)
	}
	if len(pixels) > 0 {
		b.WriteString(`<script src="/.sooquna/pixels.js?v=` + scriptVersion + `" defer></script>`)
	}
	_ = pageType
	return template.HTML(b.String()) //nolint:gosec // our own scripts; config is JSON escaped for <script>
}

func safeJSON(b []byte) string {
	return strings.NewReplacer("<", `<`, ">", `>`, "&", `&`, " ", ` `, " ", ` `).Replace(string(b))
}

func regionList() []string {
	out := make([]string, 0, len(consentRegions))
	for c := range consentRegions {
		out = append(out, c)
	}
	return out
}

// The consent banner's text in every platform language that has it:
// locales/<code>.json (docs/I18N.md).
//
//go:embed locales
var localesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

func consentText(lang string) map[string]string {
	return map[string]string{"message": msgs.T(lang, "consent.message"), "accept": msgs.T(lang, "consent.accept"),
		"decline": msgs.T(lang, "consent.decline")}
}

// clientPixels are the public ids the storefront loads (never secrets),
// cached a minute per store.
func (s *Service) clientPixels(ctx context.Context, tx db.TenantTx) (map[string]any, error) {
	key := cache.ForStore(tx.StoreID()).Key("pixels_client")
	if s.rc != nil {
		if raw, err := s.rc.Get(ctx, key).Bytes(); err == nil {
			var out map[string]any
			if json.Unmarshal(raw, &out) == nil {
				return out, nil
			}
		}
	}
	out := map[string]any{}
	rows, err := tx.Query(ctx, `SELECT provider, config FROM customer_event_integrations WHERE enabled`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var p string
		var raw []byte
		if rows.Scan(&p, &raw) != nil {
			continue
		}
		var c map[string]string
		_ = json.Unmarshal(raw, &c)
		switch p {
		case "ga4":
			out["ga4"] = c["measurement_id"]
		case "google_ads":
			out["google_ads"], out["google_ads_label"] = c["conversion_id"], c["conversion_label"]
		case "meta", "tiktok", "snapchat":
			out[p] = c["pixel_id"]
		}
	}
	rows.Close()
	var custom []string
	rows, err = tx.Query(ctx, `SELECT id, updated_at FROM custom_pixels WHERE enabled ORDER BY created_at`)
	if err == nil {
		h := sha256.New()
		for rows.Next() {
			var id uuid.UUID
			var at time.Time
			if rows.Scan(&id, &at) == nil {
				custom = append(custom, id.String())
				h.Write([]byte(id.String() + at.String()))
			}
		}
		rows.Close()
		for _, p := range s.storeAppPixels(ctx, tx) {
			custom = append(custom, "app:"+p.App)
			h.Write([]byte(p.Key))
		}
		if len(custom) > 0 {
			out["custom"] = custom
			out["custom_key"] = hex.EncodeToString(h.Sum(nil))[:12]
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	if s.rc != nil {
		raw, _ := json.Marshal(out)
		_ = s.rc.Set(ctx, key, raw, time.Minute).Err()
	}
	return out, nil
}
