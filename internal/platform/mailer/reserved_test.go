package mailer

import "testing"

func TestReserved(t *testing.T) {
	for addr, want := range map[string]bool{
		"fatima.alkuwari12@example.com": true, "a@mail.example.org": true, "owner@sooquna.test": true, "x@foo.invalid": true,
		"y@localhost": true, "z@shop.localhost": true, "real@gmail.com": false, "owner@sooquna.com": false, "a@examples.com": false,
		"no-at-sign": false,
	} {
		if got := Reserved(addr); got != want {
			t.Errorf("Reserved(%q) = %v, want %v", addr, got, want)
		}
	}
}
