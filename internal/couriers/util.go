package couriers

import (
	"sort"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// tracked orders events oldest first and takes the status from the latest
// event that has one.
func tracked(events []Event, status func(Event) Status) Tracking {
	sort.SliceStable(events, func(i, j int) bool { return events[i].At.Before(events[j].At) })
	t := Tracking{Events: events}
	for _, e := range events {
		if st := status(e); st != StatusNone {
			t.Status = st
		}
	}
	return t
}

// exponent is the currency's minor units (3 for KWD, BHD, OMR).
func exponent(currency string) int {
	if e, err := money.Currency(currency).Exponent(); err == nil {
		return e
	}
	return 2
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}
