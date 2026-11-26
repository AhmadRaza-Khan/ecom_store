package support

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestValidate(t *testing.T) {
	_, err := validate(Input{Topic: "orders", Subject: "Order stuck", Message: "short"})
	if err == nil {
		t.Fatal("a 5-character message passed")
	}
	if _, err := validate(Input{Topic: "nonsense", Subject: "x", Message: "long enough message"}); err == nil {
		t.Fatal("an unknown topic passed")
	}
	if _, err := validate(Input{Message: "long enough message"}); err == nil {
		t.Fatal("no subject passed")
	}
	many := make([]ClientError, 8)
	for i := range many {
		many[i] = ClientError{Status: 400 + i, Code: "c", At: time.Now()}
	}
	r, err := validate(Input{Subject: "  Payments \n failing ", Message: "My card payments fail since this morning.", Page: "javascript:alert(1)", Errors: many})
	if err != nil {
		t.Fatal(err)
	}
	if r.Topic != "other" || r.Subject != "Payments failing" || r.Page != "" {
		t.Fatalf("not normalized: %+v", r)
	}
	if len(r.Errors) != 5 || r.Errors[0].Status != 403 || r.Errors[4].Status != 407 {
		t.Fatalf("errors: want the newest 5, got %+v", r.Errors)
	}
}

func TestReference(t *testing.T) {
	re := regexp.MustCompile(`^SQ-[A-HJ-NP-Z2-9]{6}$`)
	seen := map[string]bool{}
	for range 200 {
		ref := reference()
		if !re.MatchString(ref) {
			t.Fatalf("bad reference %q", ref)
		}
		seen[ref] = true
	}
	if len(seen) < 195 {
		t.Fatalf("references repeat too often: %d distinct of 200", len(seen))
	}
}

func TestMessage(t *testing.T) {
	at := time.Date(2026, 11, 26, 9, 30, 0, 0, time.UTC)
	m := Message(NotifyArgs{To: "support@example.com", AdminURL: "https://admin.example.com/", Request: Request{
		Reference: "SQ-ABC234", Topic: "payments", Subject: "Cards declined", Message: "Every card payment fails.",
		Page: "/store/dates/orders", StoreID: uuid.Nil, StoreHandle: "dates", StoreName: "Doha Dates", UserName: "Mona",
		UserEmail: "mona@example.com", Role: "owner", ReceivedAt: at,
		Errors: []ClientError{{Status: 502, Code: "gateway_unavailable", Message: "The gateway didn't answer.", RequestID: "req-1", Path: "/payments", At: at}},
	}})
	if m.To != "support@example.com" || m.ReplyTo != "mona@example.com" {
		t.Fatalf("addresses: %+v", m)
	}
	if m.Subject != "[SQ-ABC234] Cards declined — Doha Dates (payments)" {
		t.Fatalf("subject: %q", m.Subject)
	}
	for _, want := range []string{"https://admin.example.com/store/dates", "/store/dates/orders", "502 gateway_unavailable", "request req-1", "Every card payment fails."} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("body lacks %q:\n%s", want, m.Text)
		}
	}
}
