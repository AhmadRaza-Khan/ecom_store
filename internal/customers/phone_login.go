package customers

// Signing in with a code sent on WhatsApp (specs 10 §4 passwordless,
// specs-v2/58 OTP). Many GCC buyers identify by phone: the code goes to the
// number on the store's WhatsApp (an AUTHENTICATION template), and a number
// with no account gets one, as an email does.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/customers/customersdb"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/phone"
)

const loginCodeType = "customer_login_code"

var ErrPhoneLoginOff = errs.Invalid("phone_login_unavailable", "Signing in with a phone number isn't available. Use your email instead.")

func (s *Service) phoneLoginOn(ctx context.Context, tx db.TenantTx, c customersdb.CustomerSetting) bool {
	return c.Accounts != "disabled" && c.LoginMethod == "passwordless" && s.notify != nil && s.notify.WhatsAppTemplateReady(ctx, tx, loginCodeType)
}

// RequestPhoneCode sends a 6-digit sign-in code on WhatsApp. It answers the
// same whether or not the number has an account.
func (s *Service) RequestPhoneCode(ctx context.Context, rawPhone, locale string, c Client) error {
	ph, err := normalizeLoginPhone(ctx, rawPhone)
	if err != nil {
		return err
	}
	if err := s.throttled(ctx, ph, c); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		set, err := s.accountsOn(ctx, tx)
		if err != nil {
			return err
		}
		if !s.phoneLoginOn(ctx, tx, set) {
			return ErrPhoneLoginOff
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM customer_otp_challenges WHERE phone = $1 AND created_at > now() - interval '1 hour'`, ph).Scan(&n); err != nil {
			return err
		} else if n >= otpPerHour {
			return errs.RateLimited("too_many_codes", "Too many codes requested. Try again later.", time.Hour)
		}
		code, id := sixDigits(), ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO customer_otp_challenges (store_id, id, phone, code_hash, expires_at) VALUES ($1, $2, $3, $4, $5)`,
			tx.StoreID(), id, ph, otpHash(tx.StoreID(), ph, code), time.Now().Add(otpTTL)); err != nil {
			return err
		}
		name := ""
		if cu, err := q.CustomerByPhone(ctx, &ph); err == nil {
			name = cu.FirstName
			if locale == "" {
				locale = cu.Locale
			}
		}
		return s.notify.Send(ctx, tx, notify.Email{Type: loginCodeType, Phone: ph, Name: name, Locale: locale, EventID: id.String(),
			RelatedType: "customer_otp", RelatedID: id.String(), Vars: map[string]string{"code": code}})
	})
}

// VerifyPhoneCode signs in with a code sent on WhatsApp, creating the
// account on first sign-in.
func (s *Service) VerifyPhoneCode(ctx context.Context, rawPhone, code string, c Client) (Session, error) {
	ph, err := normalizeLoginPhone(ctx, rawPhone)
	if err != nil {
		return Session{}, err
	}
	if err := s.throttled(ctx, ph, c); err != nil {
		return Session{}, err
	}
	latest := func(ctx context.Context, tx db.TenantTx) (id uuid.UUID, hash []byte, err error) {
		err = tx.QueryRow(ctx, `SELECT id, code_hash FROM customer_otp_challenges WHERE phone = $1 AND consumed_at IS NULL AND expires_at > now()
			ORDER BY created_at DESC LIMIT 1`, ph).Scan(&id, &hash)
		return id, hash, err
	}
	var sess Session
	err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := s.accountsOn(ctx, tx); err != nil {
			return err
		}
		id, hash, err := latest(ctx, tx)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidCode
		}
		if err != nil {
			return err
		}
		var attempts int
		if err := tx.QueryRow(ctx, `UPDATE customer_otp_challenges SET attempts = attempts + 1 WHERE id = $1 RETURNING attempts`, id).Scan(&attempts); err != nil {
			return err
		}
		if attempts > otpMaxAttempts || !crypto.Equal(hash, otpHash(tx.StoreID(), ph, strings.TrimSpace(code))) {
			return ErrInvalidCode
		}
		if t, err := tx.Exec(ctx, `UPDATE customer_otp_challenges SET consumed_at = now() WHERE id = $1 AND consumed_at IS NULL`, id); err != nil || t.RowsAffected() == 0 {
			return errors.Join(err, ErrInvalidCode)
		}
		cust, err := q.CustomerByPhone(ctx, &ph)
		if errors.Is(err, pgx.ErrNoRows) {
			p := ph
			if cust, err = s.create(customerActor(ctx, uuid.Nil, ""), tx, q, CustomerInput{Phone: &p, Source: "account"}); err != nil {
				return err
			}
			if err := s.record(ctx, tx, cust.ID, "account.created", nil); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if cust, err = s.readyForSignIn(ctx, tx, q, cust); err != nil {
			return err
		}
		if sess, err = s.startSession(ctx, tx, cust.ID, c); err != nil {
			return err
		}
		return s.record(customerActor(ctx, cust.ID, cust.FirstName), tx, cust.ID, "account.signed_in", map[string]any{"method": "whatsapp_code"})
	})
	if errors.Is(err, ErrInvalidCode) {
		s.failed(ctx, ph, c)
		// The attempt counter must survive the failed transaction.
		_ = s.inStore(ctx, func(tx db.TenantTx, _ *customersdb.Queries) error {
			if id, _, err := latest(ctx, tx); err == nil {
				_, err = tx.Exec(ctx, `UPDATE customer_otp_challenges SET attempts = attempts + 1 WHERE id = $1`, id)
				return err
			}
			return nil
		})
		return Session{}, ErrInvalidCode
	}
	if err == nil {
		_ = s.throttle.Success(ctx, realm(current(ctx).ID), ph, c.IP.String())
	}
	return sess, err
}

func normalizeLoginPhone(ctx context.Context, raw string) (string, error) {
	p, err := phone.Normalize(raw, current(ctx).Country)
	if err != nil || p == "" {
		return "", fieldErr("phone", "invalid", "Enter a valid phone number.")
	}
	return p, nil
}
