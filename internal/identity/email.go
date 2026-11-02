package identity

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"strings"

	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/platform/emailart"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/mailer"
)

//go:embed locales/*.json
var localesFS embed.FS

// Messages is the identity realm's string catalog (emails; pages use the auth catalog).
var Messages = i18n.MustLoad(localesFS, "locales")

// Email templates. Module 23 replaces this with merchant-editable notification
// templates; account security emails stay platform-owned.
const (
	EmailVerify          = "verify_email"
	EmailResetPassword   = "reset_password"
	EmailPasswordChanged = "password_changed"
	EmailNewDevice       = "new_device_login"
	EmailChangeConfirm   = "change_email_confirm"
	EmailChangeNotice    = "change_email_notice"
	EmailTokenReuse      = "token_reuse"
	EmailMFAChanged      = "mfa_changed"

	// Store access emails (sent by package authz).
	EmailStaffInvitation      = "staff_invitation"
	EmailOwnershipTransferReq = "ownership_transfer_request"
	EmailOwnershipTransferred = "ownership_transferred"
	EmailOrgInvitation        = "org_invitation"
)

// SendEmailArgs is enqueued in the same transaction as the change it reports.
// Vars feed message placeholders; "link" (if set) becomes the action button.
type SendEmailArgs struct {
	Template string            `json:"template"`
	To       string            `json:"to"`
	Locale   string            `json:"locale"`
	Vars     map[string]string `json:"vars"`
}

func (SendEmailArgs) Kind() string { return "identity.send_email" }

func (SendEmailArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 8}
}

// SendEmailWorker renders and sends identity emails.
type SendEmailWorker struct {
	river.WorkerDefaults[SendEmailArgs]
	Mailer mailer.Mailer
	// ArtBase is the API's URL, which serves the emails' pictures
	// (emailart); empty sends them without.
	ArtBase string
}

func (w *SendEmailWorker) Work(ctx context.Context, job *river.Job[SendEmailArgs]) error {
	msg, err := RenderEmail(job.Args, w.ArtBase)
	if err != nil {
		return river.JobCancel(err) // a bad template never succeeds on retry
	}
	if _, err := w.Mailer.Send(ctx, msg); err != nil {
		if errors.Is(err, mailer.ErrPermanent) {
			return river.JobCancel(err) // bad address or sender: retrying won't help
		}
		return err
	}
	return nil
}

var emailHTML = template.Must(template.New("email").Parse(`<!doctype html>
<html lang="{{.Lang}}" dir="{{.Dir}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>{{.Subject}}</title></head>
<body style="margin:0;padding:24px;background:#f5f5f4;font-family:-apple-system,Segoe UI,Tahoma,Arial,sans-serif;color:#1c1917">
<table role="presentation" width="100%" style="max-width:560px;margin:0 auto;background:#fff;border-radius:8px">
{{if .Logo}}<tr><td style="padding:24px 32px 20px;text-align:start"><img src="{{.Logo}}" width="160" height="37" alt="Sooquna" style="display:block;border:0;height:auto"></td></tr>{{end}}
{{if .Header}}<tr><td bgcolor="{{.Band}}" style="background:{{.Band}};padding:0;line-height:0;font-size:0"><img src="{{.Header}}" width="560" alt="" style="display:block;width:100%;max-width:560px;height:auto;border:0"></td></tr>{{end}}
<tr><td style="padding:32px;text-align:start">
<p style="margin:0 0 16px">{{.Greeting}}</p>
<p style="margin:0 0 24px;line-height:1.6">{{.Body}}</p>
{{if .Link}}<p style="margin:0 0 24px"><a href="{{.Link}}" style="display:inline-block;background:#8A1538;color:#fff;padding:12px 20px;border-radius:6px;text-decoration:none">{{.Action}}</a></p>
<p style="margin:0 0 24px;font-size:13px;color:#57534e">{{.Fallback}}<br><span dir="ltr" style="word-break:break-all">{{.Link}}</span></p>{{end}}
<p style="margin:0;font-size:12px;color:#78716c">{{.Footer}}</p>
</td></tr></table></body></html>`))

// RenderEmail builds the localized message (subject, text and HTML), with
// Sooquna's logo and the template's header picture from artBase (the API's
// URL; empty leaves them out).
func RenderEmail(a SendEmailArgs, artBase string) (mailer.Message, error) {
	if Messages.T(a.Locale, "email."+a.Template+".subject") == "email."+a.Template+".subject" {
		return mailer.Message{}, fmt.Errorf("identity: unknown email template %q", a.Template)
	}
	// Vars named "<x>_key" hold message keys; they are translated into "<x>".
	vars := make([]string, 0, len(a.Vars)*2)
	for k, v := range a.Vars {
		if name, ok := strings.CutSuffix(k, "_key"); ok {
			vars = append(vars, name, Messages.T(a.Locale, "email."+v))
			continue
		}
		vars = append(vars, k, v)
	}
	t := func(key string) string { return Messages.T(a.Locale, "email."+key, vars...) }
	name := a.Vars["name"]
	if name == "" {
		name = a.To
	}
	d := struct {
		Lang, Dir, Subject, Greeting, Body, Action, Link, Fallback, Footer string
		Logo, Header                                                       string
		Band                                                               template.CSS
	}{
		Logo:   emailart.URL(artBase, emailart.Logo),
		Header: emailart.URL(artBase, emailart.Header(a.Template, emailart.Brand)),
		Band:   emailart.Brand,
		Lang:   a.Locale, Dir: i18n.Dir(a.Locale),
		Subject:  t(a.Template + ".subject"),
		Greeting: Messages.T(a.Locale, "email.greeting", "name", name),
		Body:     t(a.Template + ".body"),
		Link:     a.Vars["link"],
		Fallback: t("link_fallback"),
		Footer:   t("footer"),
	}
	if d.Link != "" {
		d.Action = t(a.Template + ".action")
	}

	var text strings.Builder
	text.WriteString(d.Greeting + "\n\n" + d.Body + "\n\n")
	if d.Link != "" {
		text.WriteString(d.Action + ": " + d.Link + "\n\n")
	}
	text.WriteString("--\n" + d.Footer + "\n")

	var html bytes.Buffer
	if err := emailHTML.Execute(&html, d); err != nil {
		return mailer.Message{}, err
	}
	return mailer.Message{To: a.To, Subject: d.Subject, Text: text.String(), HTML: html.String()}, nil
}
