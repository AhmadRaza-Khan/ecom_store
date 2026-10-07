package shipping

import (
	"fmt"
	"regexp"
	"slices"
	"time"
)

// Schedule is a location's local delivery calendar (specs 14 §2): weekly time
// windows with a capacity each, a same-day cut-off, lead time, how far ahead
// customers can book, and blackout dates.
type Schedule struct {
	Slots         []SlotDef `json:"slots"`
	SameDayCutoff string    `json:"same_day_cutoff"` // "HH:MM"; "" = no same-day delivery limit beyond the slot start
	LeadDays      int       `json:"lead_days"`       // 0 = same day possible
	DaysAhead     int       `json:"days_ahead"`      // dates offered, from today
	BlackoutDates []string  `json:"blackout_dates"`  // YYYY-MM-DD
}

type SlotDef struct {
	Days     []int  `json:"days"` // 0 = Sunday … 6 = Saturday
	Start    string `json:"start"`
	End      string `json:"end"`
	Capacity int    `json:"capacity"` // deliveries per slot per day
}

func (s SlotDef) Key() string { return s.Start + "-" + s.End }

var hhmm = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Normalize fills defaults; Validate returns the first problem as
// (field, message).
func (s *Schedule) Normalize() {
	if s.DaysAhead == 0 {
		s.DaysAhead = 7
	}
	if s.Slots == nil {
		s.Slots = []SlotDef{}
	}
	if s.BlackoutDates == nil {
		s.BlackoutDates = []string{}
	}
	for i := range s.Slots {
		slices.Sort(s.Slots[i].Days)
		s.Slots[i].Days = slices.Compact(s.Slots[i].Days)
	}
	slices.Sort(s.BlackoutDates)
	s.BlackoutDates = slices.Compact(s.BlackoutDates)
}

func (s Schedule) Validate() (string, string) {
	switch {
	case s.LeadDays < 0 || s.LeadDays > 30:
		return "schedule.lead_days", "Lead time is 0 to 30 days."
	case s.DaysAhead < 1 || s.DaysAhead > 60:
		return "schedule.days_ahead", "Customers can book 1 to 60 days ahead."
	case s.LeadDays >= s.DaysAhead:
		return "schedule.days_ahead", "Offer more days than the lead time."
	case s.SameDayCutoff != "" && !hhmm.MatchString(s.SameDayCutoff):
		return "schedule.same_day_cutoff", "Use a time like 14:00."
	case len(s.Slots) > 50:
		return "schedule.slots", "Add at most 50 time slots."
	case len(s.BlackoutDates) > 366:
		return "schedule.blackout_dates", "Add at most 366 blackout dates."
	}
	for _, d := range s.BlackoutDates {
		if _, err := time.Parse(time.DateOnly, d); err != nil {
			return "schedule.blackout_dates", "Dates look like 2026-12-18."
		}
	}
	seen := map[string]bool{}
	for i, sl := range s.Slots {
		f := fmt.Sprintf("schedule.slots[%d]", i)
		switch {
		case !hhmm.MatchString(sl.Start) || !hhmm.MatchString(sl.End):
			return f, "Use times like 10:00."
		case sl.End <= sl.Start:
			return f, "A slot ends after it starts."
		case len(sl.Days) == 0:
			return f, "Choose at least one day."
		case sl.Capacity < 1 || sl.Capacity > 10000:
			return f, "Capacity is 1 to 10,000 deliveries."
		}
		for _, d := range sl.Days {
			if d < 0 || d > 6 {
				return f, "Days go from 0 (Sunday) to 6 (Saturday)."
			}
			k := fmt.Sprintf("%d %s", d, sl.Key())
			if seen[k] {
				return f, "Two slots have the same day and times."
			}
			seen[k] = true
		}
	}
	return "", ""
}

// SlotFor finds the slot definition for a date and key.
func (s Schedule) SlotFor(day time.Time, key string) (SlotDef, bool) {
	wd := int(day.Weekday())
	for _, sl := range s.Slots {
		if sl.Key() == key && slices.Contains(sl.Days, wd) {
			return sl, true
		}
	}
	return SlotDef{}, false
}

type DayAvailability struct {
	Date  string             `json:"date"`
	Slots []SlotAvailability `json:"slots"`
}

type SlotAvailability struct {
	Key       string `json:"key"`
	Start     string `json:"start"`
	End       string `json:"end"`
	Capacity  int    `json:"capacity"`
	Remaining int    `json:"remaining"`
	Available bool   `json:"available"`
}

// Bookable reports whether a slot on a day can still be booked at now (in
// the store's time zone), ignoring capacity.
func (s Schedule) Bookable(now time.Time, day time.Time, sl SlotDef) bool {
	// Calendar days apart (UTC dates: no daylight-saving surprises).
	offset := int(time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC).
		Sub(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)).Hours() / 24)
	if offset < s.LeadDays || offset >= s.DaysAhead || slices.Contains(s.BlackoutDates, day.Format(time.DateOnly)) {
		return false
	}
	if offset == 0 {
		clock := now.Format("15:04")
		if s.SameDayCutoff != "" && clock >= s.SameDayCutoff {
			return false
		}
		if clock >= sl.Start {
			return false // the window has started
		}
	}
	return true
}

// Availability lists the bookable dates and slots from now. booked maps
// "YYYY-MM-DD|key" to the number of bookings.
func (s Schedule) Availability(now time.Time, booked map[string]int) []DayAvailability {
	out := []DayAvailability{}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for i := s.LeadDays; i < s.DaysAhead; i++ {
		day := today.AddDate(0, 0, i)
		date := day.Format(time.DateOnly)
		if slices.Contains(s.BlackoutDates, date) {
			continue
		}
		var slots []SlotAvailability
		for _, sl := range s.Slots {
			if !slices.Contains(sl.Days, int(day.Weekday())) {
				continue
			}
			rem := max(0, sl.Capacity-booked[date+"|"+sl.Key()])
			slots = append(slots, SlotAvailability{Key: sl.Key(), Start: sl.Start, End: sl.End, Capacity: sl.Capacity, Remaining: rem,
				Available: rem > 0 && s.Bookable(now, day, sl)})
		}
		if len(slots) == 0 {
			continue
		}
		slices.SortFunc(slots, func(a, b SlotAvailability) int {
			if a.Start < b.Start {
				return -1
			}
			if a.Start > b.Start {
				return 1
			}
			return 0
		})
		out = append(out, DayAvailability{Date: date, Slots: slots})
	}
	return out
}
