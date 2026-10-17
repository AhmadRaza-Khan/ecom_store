package storefrontapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

var errCustomerToken = errs.Unauthenticated("invalid_customer_token", "The customer access token is missing, invalid or expired.")

// POST /customer/token {email, password} → {access_token, expires_at}.
// The token is a customer session: send it as X-Sooquna-Customer-Access-Token.
func (s *Service) httpLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decode(r, &in); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	sess, err := s.customers.Login(r.Context(), in.Email, in.Password,
		customers.Client{IP: httpx.ClientIP(r, s.cfg.ClientIPSource), UserAgent: r.UserAgent()})
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	reply(w, r, http.StatusCreated, map[string]any{"access_token": sess.Token, "expires_at": sess.ExpiresAt.UTC().Format(time.RFC3339)}, nil)
}

// POST /customer {email, password, first_name, last_name, accepts_marketing}
// creates an account (classic sign-in) and signs it in. An email that already
// has a guest history gets an activation email instead (202, no token).
func (s *Service) httpRegister(w http.ResponseWriter, r *http.Request) {
	var in customers.RegisterInput
	if err := decode(r, &in); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	sess, emailed, err := s.customers.Register(r.Context(), in,
		customers.Client{IP: httpx.ClientIP(r, s.cfg.ClientIPSource), UserAgent: r.UserAgent()})
	switch {
	case err != nil:
		reply(w, r, 0, nil, err)
	case emailed:
		reply(w, r, http.StatusAccepted, map[string]any{"activation_email_sent": true}, nil)
	default:
		reply(w, r, http.StatusCreated, map[string]any{"access_token": sess.Token, "expires_at": sess.ExpiresAt.UTC().Format(time.RFC3339)}, nil)
	}
}

func (s *Service) httpLogout(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.Header.Get("X-Sooquna-Customer-Access-Token"))
	if token == "" {
		reply(w, r, 0, nil, errCustomerToken)
		return
	}
	reply(w, r, 0, nil, s.customers.SignOut(r.Context(), token))
}

func (s *Service) session(r *http.Request) (customers.Session, error) {
	token := strings.TrimSpace(r.Header.Get("X-Sooquna-Customer-Access-Token"))
	sess, err := s.customers.SessionFor(r.Context(), token)
	if err != nil {
		return sess, errCustomerToken
	}
	return sess, nil
}

func signedOut(err error) error {
	if errors.Is(err, customers.ErrSignedOut) {
		return errCustomerToken
	}
	return err
}

func (s *Service) httpCustomer(w http.ResponseWriter, r *http.Request) {
	sess, err := s.session(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	p, err := s.customers.Me(r.Context(), sess)
	reply(w, r, http.StatusOK, p, signedOut(err))
}

func (s *Service) httpCustomerOrders(w http.ResponseWriter, r *http.Request) {
	sess, err := s.session(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	list, err := s.customers.MyOrders(r.Context(), sess)
	reply(w, r, http.StatusOK, map[string]any{"data": list}, signedOut(err))
}
