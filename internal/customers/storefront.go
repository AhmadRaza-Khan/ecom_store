package customers

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

// SessionCookie holds the buyer's session on the store's own domain
// (specs 01 §4). Never shared with the platform or other stores.
const SessionCookie = "__sooquna_cs"

// csrfHeader must accompany every storefront account request; a
// cross-site form cannot set it, and Origin must match the store host.
const csrfHeader = "X-Sooquna-Storefront"

var errCSRF = errs.Forbidden("csrf", "Reload the page and try again.")

type sessionCtxKey struct{}

// StorefrontRoutes mounts /account/api on the storefront (the store is
// already resolved from the Host header). Theme pages (modules 17/18) call
// these endpoints.
func (s *Service) StorefrontRoutes(r chi.Router, limiter *ratelimit.Limiter) {
	r.Route("/account/api", func(r chi.Router) {
		r.Use(s.csrf)
		if limiter != nil {
			r.Use(s.rateLimit(limiter))
		}
		r.Get("/settings", s.sfSettings)
		r.Post("/code", s.sfRequestCode)
		r.Post("/code/verify", s.sfVerifyCode)
		r.Post("/phone-code", s.sfRequestPhoneCode)
		r.Post("/phone-code/verify", s.sfVerifyPhoneCode)
		r.Post("/login", s.sfLogin)
		r.Post("/register", s.sfRegister)
		r.Post("/activate", s.sfActivate)
		r.Post("/activate/decline", s.sfDecline)
		r.Post("/password/forgot", s.sfForgot)
		r.Post("/password/reset", s.sfReset)
		r.Post("/logout", s.sfLogout)
		r.Group(func(r chi.Router) {
			r.Use(s.requireSession)
			r.Get("/me", s.sfMe)
			r.Patch("/me", s.sfUpdateMe)
			r.Get("/orders", s.sfOrders)
			r.Post("/addresses", s.sfAddAddress)
			r.Patch("/addresses/{address_id}", s.sfUpdateAddress)
			r.Delete("/addresses/{address_id}", s.sfDeleteAddress)
			r.Post("/addresses/{address_id}/default", s.sfDefaultAddress)
			r.Post("/data-requests", s.sfDataRequest)
		})
	})
}

func hostOnly(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}

func (s *Service) csrf(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get(csrfHeader) == "" {
				httpx.WriteError(w, r, errCSRF)
				return
			}
			if o := r.Header.Get("Origin"); o != "" {
				u, err := url.Parse(o)
				if err != nil || !strings.EqualFold(hostOnly(u.Host), hostOnly(r.Host)) {
					httpx.WriteError(w, r, errCSRF)
					return
				}
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (s *Service) clientOf(r *http.Request) Client {
	return Client{UserAgent: r.UserAgent(), IP: httpx.ClientIP(r, s.cfg.ClientIPSource)}
}

// rateLimit caps account requests per IP and store (codes and passwords are
// also throttled per email).
func (s *Service) rateLimit(l *ratelimit.Limiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				key := cache.GlobalKey("rl", "customer_account", current(r.Context()).ID.String(), s.clientOf(r).IP.String())
				res, err := l.Allow(r.Context(), key, ratelimit.PerMinute(30, 10))
				if err == nil && !res.Allowed {
					httpx.WriteError(w, r, errs.RateLimited("rate_limited", "Too many requests. Try again in a minute.", time.Minute))
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (s *Service) setCookie(w http.ResponseWriter, sess Session) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: sess.Token, Path: "/", MaxAge: int(SessionTTL.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func cookieToken(r *http.Request) string {
	if c, err := r.Cookie(SessionCookie); err == nil {
		return c.Value
	}
	return ""
}

func (s *Service) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, err := s.SessionFor(r.Context(), cookieToken(r))
		if err != nil {
			clearCookie(w)
			httpx.WriteError(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionCtxKey{}, sess)))
	})
}

func sessionOf(r *http.Request) Session {
	sess, _ := r.Context().Value(sessionCtxKey{}).(Session)
	return sess
}

// signedIn answers a successful sign-in: cookie plus the profile.
func (s *Service) signedIn(w http.ResponseWriter, r *http.Request, sess Session, err error) {
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	s.setCookie(w, sess)
	p, err := s.Me(r.Context(), sess)
	respond(w, r, http.StatusOK, map[string]any{"customer": p}, err)
}

func (s *Service) sfSettings(w http.ResponseWriter, r *http.Request) {
	c, err := s.AccountSettings(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"accounts": c.Accounts, "login_method": c.LoginMethod, "phone_login": c.PhoneLogin}, err)
}

type emailInput struct {
	Email string `json:"email"`
}

func (s *Service) sfRequestCode(w http.ResponseWriter, r *http.Request) {
	in, err := decode[emailInput](w, r)
	if err == nil {
		err = s.RequestCode(r.Context(), in.Email, s.clientOf(r))
	}
	respond(w, r, http.StatusAccepted, map[string]bool{"sent": true}, err)
}

func (s *Service) sfRequestPhoneCode(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		Phone  string `json:"phone"`
		Locale string `json:"locale"`
	}](w, r)
	if err == nil {
		err = s.RequestPhoneCode(r.Context(), in.Phone, in.Locale, s.clientOf(r))
	}
	respond(w, r, http.StatusAccepted, map[string]bool{"sent": true}, err)
}

func (s *Service) sfVerifyPhoneCode(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		Phone string `json:"phone"`
		Code  string `json:"code"`
	}](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	sess, err := s.VerifyPhoneCode(r.Context(), in.Phone, in.Code, s.clientOf(r))
	s.signedIn(w, r, sess, err)
}

func (s *Service) sfVerifyCode(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	sess, err := s.VerifyCode(r.Context(), in.Email, in.Code, s.clientOf(r))
	s.signedIn(w, r, sess, err)
}

func (s *Service) sfLogin(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	sess, err := s.Login(r.Context(), in.Email, in.Password, s.clientOf(r))
	s.signedIn(w, r, sess, err)
}

func (s *Service) sfRegister(w http.ResponseWriter, r *http.Request) {
	in, err := decode[RegisterInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	sess, emailed, err := s.Register(r.Context(), in, s.clientOf(r))
	if err == nil && emailed {
		// The email belongs to an existing customer: they confirm by email.
		respond(w, r, http.StatusAccepted, map[string]bool{"activation_sent": true}, nil)
		return
	}
	s.signedIn(w, r, sess, err)
}

type tokenInput struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

func (s *Service) sfActivate(w http.ResponseWriter, r *http.Request) {
	in, err := decode[tokenInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	sess, err := s.Activate(r.Context(), in.Token, in.Password, s.clientOf(r))
	s.signedIn(w, r, sess, err)
}

func (s *Service) sfDecline(w http.ResponseWriter, r *http.Request) {
	in, err := decode[tokenInput](w, r)
	if err == nil {
		err = s.DeclineInvite(r.Context(), in.Token)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) sfForgot(w http.ResponseWriter, r *http.Request) {
	in, err := decode[emailInput](w, r)
	if err == nil {
		err = s.RequestPasswordReset(r.Context(), in.Email, s.clientOf(r))
	}
	respond(w, r, http.StatusAccepted, map[string]bool{"sent": true}, err)
}

func (s *Service) sfReset(w http.ResponseWriter, r *http.Request) {
	in, err := decode[tokenInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	sess, err := s.ResetPassword(r.Context(), in.Token, in.Password, s.clientOf(r))
	s.signedIn(w, r, sess, err)
}

func (s *Service) sfLogout(w http.ResponseWriter, r *http.Request) {
	err := s.SignOut(r.Context(), cookieToken(r))
	clearCookie(w)
	respond(w, r, 0, nil, err)
}

func (s *Service) sfMe(w http.ResponseWriter, r *http.Request) {
	p, err := s.Me(r.Context(), sessionOf(r))
	respond(w, r, http.StatusOK, map[string]any{"customer": p}, err)
}

func (s *Service) sfUpdateMe(w http.ResponseWriter, r *http.Request) {
	in, err := decode[ProfileInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	p, err := s.UpdateMe(r.Context(), sessionOf(r), in, s.clientOf(r))
	respond(w, r, http.StatusOK, map[string]any{"customer": p}, err)
}

func (s *Service) sfOrders(w http.ResponseWriter, r *http.Request) {
	list, err := s.MyOrders(r.Context(), sessionOf(r))
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) sfAddAddress(w http.ResponseWriter, r *http.Request) {
	in, err := decode[AddressInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	a, err := s.AddMyAddress(r.Context(), sessionOf(r), in)
	respond(w, r, http.StatusCreated, a, err)
}

func withAddressID(fn func(w http.ResponseWriter, r *http.Request, id uuid.UUID)) http.HandlerFunc {
	return withID("address_id", fn)
}

func (s *Service) sfUpdateAddress(w http.ResponseWriter, r *http.Request) {
	withAddressID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[AddressInput](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		a, err := s.UpdateMyAddress(r.Context(), sessionOf(r), id, in)
		respond(w, r, http.StatusOK, a, err)
	})(w, r)
}

func (s *Service) sfDeleteAddress(w http.ResponseWriter, r *http.Request) {
	withAddressID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.DeleteMyAddress(r.Context(), sessionOf(r), id))
	})(w, r)
}

func (s *Service) sfDefaultAddress(w http.ResponseWriter, r *http.Request) {
	withAddressID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.SetMyDefaultAddress(r.Context(), sessionOf(r), id))
	})(w, r)
}

func (s *Service) sfDataRequest(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		Kind string `json:"kind"`
	}](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	p, err := s.RequestMyData(r.Context(), sessionOf(r), in.Kind)
	respond(w, r, http.StatusAccepted, p, err)
}

// ClearSessionCookie signs the browser out (hosted account pages).
func ClearSessionCookie(w http.ResponseWriter) { clearCookie(w) }
