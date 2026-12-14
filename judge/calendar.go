package judge

import (
	"fmt"
	"strings"
	"time"
)

// Span is local days from Start (included) to End (excluded), as the chat's
// queries write periods.
type Span struct{ Start, End time.Time }

func (s Span) String() string {
	return s.Start.Format("2006-01-02") + " to " + s.End.Format("2006-01-02")
}

// Calendar is the chat's period words resolved at the local time a
// question was asked. The judge gets it so that it never has to count days:
// it is the same for every question asked that day, and holds nothing of a
// question's expected interpretation.
type Calendar struct {
	Today, Yesterday, BeforeYesterday Span
	ThisWeek, LastWeek                Span // Monday to Sunday
	ThisMonth, LastMonth              Span
	Last7Days                         Span // today included
}

// CalendarAt resolves the period words at t, in t's location.
func CalendarAt(t time.Time) Calendar {
	y, m, d := t.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, t.Location())
	day := func(n int) time.Time { return today.AddDate(0, 0, n) }
	monday := day(-((int(today.Weekday()) + 6) % 7))
	first := time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
	return Calendar{
		Today:           Span{day(0), day(1)},
		Yesterday:       Span{day(-1), day(0)},
		BeforeYesterday: Span{day(-2), day(-1)},
		ThisWeek:        Span{monday, monday.AddDate(0, 0, 7)},
		LastWeek:        Span{monday.AddDate(0, 0, -7), monday},
		ThisMonth:       Span{first, first.AddDate(0, 1, 0)},
		LastMonth:       Span{first.AddDate(0, -1, 0), first},
		Last7Days:       Span{day(-6), day(1)},
	}
}

// LastDays is the last n days, today included.
func (c Calendar) LastDays(n int) Span {
	return Span{c.Today.End.AddDate(0, 0, -n), c.Today.End}
}

// Text is the calendar as the judge reads it, in the queries' form.
func (c Calendar) Text() string {
	var b strings.Builder
	b.WriteString("Calendar on that day, in the queries' form (end excluded):\n")
	for _, l := range []struct {
		name string
		s    Span
	}{
		{"today (" + c.Today.Start.Format("Monday") + ")", c.Today},
		{"yesterday", c.Yesterday},
		{"the day before yesterday", c.BeforeYesterday},
		{"this week (Monday to Sunday)", c.ThisWeek},
		{"last week (Monday to Sunday)", c.LastWeek},
		{"this month", c.ThisMonth},
		{"last month", c.LastMonth},
		{"the last 7 days (today included)", c.Last7Days},
	} {
		fmt.Fprintf(&b, "- %s: %s\n", l.name, l.s)
	}
	return b.String()
}
