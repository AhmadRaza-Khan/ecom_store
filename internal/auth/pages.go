package auth

import (
	"bytes"
	"html/template"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"time"

	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/identity/identitydb"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
)

var pageNames = []string{"login", "signup", "mfa", "forgot", "reset", "verify", "consent", "account"}

func (h *Handler) parseTemplates() error {
	funcs := template.FuncMap{
		"fmtTime": func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.UTC().Format("2006-01-02")
		},
	}
	layout, err := template.New("layout.html").Funcs(funcs).ParseFS(templatesFS, "templates/layout.html")
	if err != nil {
		return err
	}
	h.pages = map[string]*template.Template{}
	for _, name := range pageNames {
		t, err := template.Must(layout.Clone()).ParseFS(templatesFS, path.Join("templates", name+".html"))
		if err != nil {
			return err
		}
		h.pages[name] = t
	}
	return nil
}

// page is the data every template receives.
type page struct {
	Lang, Dir                      string
	OtherLangs                     []langLink // the language switch: every platform language but this one
	CSRF, Title, AssetVersion      string
	SiteURL                        string
	TurnstileSiteKey               string
	Captcha, Wide                  bool
	ReturnTo, Email, Notice, Token string
	// Continue: back to the admin after turning on two-step verification.
	Continue              string
	Reauth, Google, Apple bool

	// mfa
	HasTOTP, HasWebAuthn bool
	// verify
	Intro, Action, Done, Button string
	// consent
	Consent consentView
	// account
	User                       identity.User
	HasPassword, MFAOn, TOTPOn bool
	RecoveryLeft               int
	Keys                       []identity.WebAuthnCredential
	Sessions                   []sessionView
	Identities                 []identitydb.UserIdentity
	Timezones                  []string
}

type consentView struct {
	Title, Intro string
	Scopes       []string
}

// T translates a key in the page's locale (templates: {{.T "key" "name" value}}).
func (p page) T(key string, args ...any) string {
	ss := make([]string, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case string:
			ss[i] = v
		case int:
			ss[i] = strconv.Itoa(v)
		default:
			ss[i] = ""
		}
	}
	return Messages.T(p.Lang, key, ss...)
}

// langLink is one entry of the language switch (named in itself).
type langLink struct{ Code, Name, URL string }

func (h *Handler) newPage(w http.ResponseWriter, r *http.Request, titleKey string) page {
	lang := localeOf(r)
	var others []langLink
	for _, l := range i18n.Languages() {
		if l.Code == lang {
			continue
		}
		q := r.URL.Query()
		q.Set("lang", l.Code)
		others = append(others, langLink{Code: l.Code, Name: l.Endonym, URL: r.URL.Path + "?" + q.Encode()})
	}
	p := page{
		Lang: lang, Dir: i18n.Dir(lang), OtherLangs: others,
		CSRF: ensureCSRF(w, r), AssetVersion: h.cfg.AssetVersion, SiteURL: h.cfg.SiteURL,
		Google: h.social["google"] != nil, Apple: h.social["apple"] != nil,
	}
	p.Title = p.T(titleKey)
	return p
}

func (h *Handler) render(w http.ResponseWriter, r *http.Request, name string, p page) {
	if p.Captcha {
		p.TurnstileSiteKey = h.cfg.TurnstileSiteKey
		if p.TurnstileSiteKey == "" {
			p.Captcha = false
		}
	}
	var buf bytes.Buffer
	if err := h.pages[name].ExecuteTemplate(&buf, "layout", p); err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func (h *Handler) loginPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	returnTo := safeReturnTo(q.Get("return_to"))
	_, user, signed := h.Current(r)
	reauth := q.Get("reauth") == "1" && signed
	if signed && !reauth {
		http.Redirect(w, r, returnTo, http.StatusFound) //nolint:gosec // G710: returnTo passed safeReturnTo (same-host allowlist)
		return
	}
	p := h.newPage(w, r, "login.title")
	p.ReturnTo, p.Reauth = returnTo, reauth
	if reauth {
		p.Title, p.Email = p.T("login.reauth_title"), user.Email
	}
	switch {
	case q.Get("logged_out") == "1", q.Get("deleted") == "1":
		p.Notice = p.T("login.logged_out")
	case q.Get("error") != "":
		p.Notice = p.T("common.error_generic")
	}
	p.Captcha = h.turnstile != nil && h.ids.CaptchaRequired(r.Context(), h.client(r).IP)
	h.render(w, r, "login", p)
}

func (h *Handler) signupPage(w http.ResponseWriter, r *http.Request) {
	if _, _, signed := h.Current(r); signed {
		http.Redirect(w, r, "/account", http.StatusFound)
		return
	}
	p := h.newPage(w, r, "signup.title")
	p.ReturnTo, p.Captcha = safeReturnTo(r.URL.Query().Get("return_to")), true
	h.render(w, r, "signup", p)
}

func (h *Handler) mfaPage(w http.ResponseWriter, r *http.Request) {
	methods, err := h.ids.ChallengeMethods(r.Context(), h.mfaToken(r))
	if err != nil {
		clearCookie(w, cookieMFA)
		http.Redirect(w, r, "/login?"+url.Values{"return_to": {r.URL.Query().Get("return_to")}}.Encode(), http.StatusFound)
		return
	}
	p := h.newPage(w, r, "mfa.title")
	for _, m := range methods {
		p.HasTOTP = p.HasTOTP || m == identity.MethodTOTP
		p.HasWebAuthn = p.HasWebAuthn || m == identity.MethodWebAuthn
	}
	h.render(w, r, "mfa", p)
}

func (h *Handler) forgotPage(w http.ResponseWriter, r *http.Request) {
	p := h.newPage(w, r, "forgot.title")
	p.Captcha = true
	h.render(w, r, "forgot", p)
}

func (h *Handler) resetPage(w http.ResponseWriter, r *http.Request) {
	p := h.newPage(w, r, "reset.title")
	p.Token = r.URL.Query().Get("token")
	h.render(w, r, "reset", p)
}

// verifyPage serves the three email links. It never acts on GET: link
// scanners in mail systems must not consume tokens or revert changes.
func (h *Handler) verifyPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p := h.newPage(w, r, "verify.title")
	switch {
	case q.Get("change") != "":
		p.Token, p.Action = q.Get("change"), "/api/email/confirm"
		p.Intro, p.Button, p.Done = p.T("verify.change_intro"), p.T("verify.change_confirm"), p.T("verify.change_done")
	case q.Get("revert") != "":
		p.Token, p.Action = q.Get("revert"), "/api/email/revert"
		p.Intro, p.Button, p.Done = p.T("verify.revert_intro"), p.T("verify.revert_confirm"), p.T("verify.revert_done")
	default:
		p.Token, p.Action = q.Get("token"), "/api/email/verify"
		p.Intro, p.Button, p.Done = p.T("verify.confirm_intro"), p.T("verify.confirm"), p.T("verify.done")
	}
	h.render(w, r, "verify", p)
}

func (h *Handler) consentPage(w http.ResponseWriter, r *http.Request) {
	returnTo := r.URL.Query().Get("return_to")
	_, user, signed := h.Current(r)
	if !signed {
		http.Redirect(w, r, h.LoginURL(h.ConsentURL(returnTo)), http.StatusFound)
		return
	}
	req, err := parseAuthorizeReturn(returnTo)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	client, err := h.oauth.ClientInfo(r.Context(), req.clientID)
	if err != nil {
		httpx.WriteError(w, r, errs.NotFound("client_not_found", "Unknown application."))
		return
	}
	p := h.newPage(w, r, "consent.title")
	scopes := req.scopes
	if len(scopes) == 0 {
		scopes = client.GetScopes()
	}
	p.Consent = consentView{Title: p.T("consent.title", "client", client.Name), Intro: p.T("consent.intro", "client", client.Name)}
	for _, s := range scopes {
		label := p.T("scope." + s)
		if label == "scope."+s {
			label = s // resource scopes from module 30 bring their own labels
		}
		p.Consent.Scopes = append(p.Consent.Scopes, label)
	}
	p.Title, p.ReturnTo, p.Email = p.Consent.Title, returnTo, user.Email
	h.render(w, r, "consent", p)
}

func (h *Handler) accountPage(w http.ResponseWriter, r *http.Request) {
	sess, user, signed := h.Current(r)
	if !signed {
		http.Redirect(w, r, h.LoginURL(r.URL.RequestURI()), http.StatusFound) // keeps ?continue=
		return
	}
	ctx := r.Context()
	p := h.newPage(w, r, "account.title")
	p.Wide, p.User = true, user
	var err error
	fail := func() { httpx.WriteError(w, r, errs.Internal(err)) }
	if p.HasPassword, err = h.ids.HasPassword(ctx, user.ID); err != nil {
		fail()
		return
	}
	if p.TOTPOn, err = h.ids.TOTPEnabled(ctx, user.ID); err != nil {
		fail()
		return
	}
	if p.Keys, err = h.ids.ListWebAuthnCredentials(ctx, user.ID); err != nil {
		fail()
		return
	}
	p.MFAOn = p.TOTPOn || len(p.Keys) > 0
	if p.RecoveryLeft, err = h.ids.RecoveryCodesRemaining(ctx, user.ID); err != nil {
		fail()
		return
	}
	if p.Sessions, err = h.sessionViews(ctx, authed{sess, user}); err != nil {
		fail()
		return
	}
	if p.Identities, err = h.ids.ListIdentities(ctx, user.ID); err != nil {
		fail()
		return
	}
	if r.URL.Query().Get("linked") == "1" {
		p.Notice = p.T("account.saved")
	}
	p.Continue = h.adminContinue(r.URL.Query().Get("continue"))
	p.Timezones = timezones()
	h.render(w, r, "account", p)
}

// timezones offered in the profile picker (free text is accepted too and
// validated against the embedded tz database). GCC zones first.
func timezones() []string {
	return []string{
		"Asia/Qatar", "Asia/Dubai", "Asia/Riyadh", "Asia/Kuwait", "Asia/Bahrain", "Asia/Muscat", "UTC",
		"Africa/Cairo", "Africa/Casablanca", "America/Chicago", "America/Los_Angeles", "America/New_York",
		"America/Sao_Paulo", "America/Toronto", "Asia/Amman", "Asia/Baghdad", "Asia/Beirut", "Asia/Dhaka",
		"Asia/Hong_Kong", "Asia/Jakarta", "Asia/Karachi", "Asia/Kolkata", "Asia/Manila", "Asia/Shanghai",
		"Asia/Singapore", "Asia/Tehran", "Asia/Tokyo", "Australia/Sydney", "Europe/Amsterdam", "Europe/Berlin",
		"Europe/Istanbul", "Europe/London", "Europe/Madrid", "Europe/Moscow", "Europe/Paris", "Europe/Rome",
	}
}
