package refset

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/idaika/iot-chat-eval/chat"
)

// A date the text gives is a claim about the data, like a figure: the
// invented-figures check removes dates before reading figures, so this check
// reads them instead. A date is right when the day (or month) overlaps the
// period of a query of the answer, or is the day of one of its rows (a week's
// bucket may start before the period): an answer for 25 October that says 24
// October is wrong.

const (
	monthsEN    = `January|February|March|April|May|June|July|August|September|October|November|December`
	monthsENAbb = `Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec`
	monthsESAll = `enero|febrero|marzo|abril|mayo|junio|julio|agosto|septiembre|octubre|noviembre|diciembre`
	ordinal     = `(?:st|nd|rd|th)?\b`
)

// textDate matches the same dates as dateTime, with their parts captured.
// One alternative per form, the longest first at each position. The
// server's dates may carry a time: the template writes a period as
// "from Oct 25, 2026 00:00 to Oct 26, 2026 00:00", end excluded.
var textDate = regexp.MustCompile(
	`\b(\d{2})/(\d{2})/(\d{4})(?: (\d{2}):(\d{2}))?\b|` + // 1-5: 25/10/2026 00:00
		`\b(\d{1,2})(?:\s*(?:-|–|al|a|y el|y)\s*(\d{1,2}))? de ((?i:` + monthsESAll + `))(?: de (\d{4}))?|` + // 6-9: del 1 al 7 de octubre de 2026
		`\b(` + monthsEN + `) (\d{1,2})` + ordinal + `(?:\s*(?:-|–|to|and)\s*(\d{1,2})` + ordinal + `)?(?:, (\d{4}))?|` + // 10-13: October 1 to 7, 2026
		`\b(\d{1,2})` + ordinal + ` (` + monthsEN + `)(?: (\d{4}))?|` + // 14-16: 3 May 2026
		`\b(` + monthsENAbb + `) (\d{1,2}), (\d{4})(?: (\d{2}):(\d{2}))?|` + // 17-21: Oct 25, 2026 00:00
		`\b(` + monthsEN + `) (\d{4})|` + // 22-23: October 2026
		`\b((?i:` + monthsESAll + `)) de (\d{4})`) // 24-25: octubre de 2026

func monthNumber(name string) int {
	name = strings.ToLower(name)
	for i, m := range strings.Split(monthsEN, "|") {
		if strings.HasPrefix(strings.ToLower(m), name) && len(name) >= 3 {
			return i + 1
		}
	}
	for i, m := range strings.Split(monthsESAll, "|") {
		if m == name {
			return i + 1
		}
	}
	return 0
}

// span is a stretch of local time, end excluded.
type span struct{ start, end time.Time }

func (s span) overlaps(o span) bool { return s.start.Before(o.end) && o.start.Before(s.end) }

const localLayout = "2006-01-02T15:04"

// periods are the stretches the answer's data covers: each query's period
// and the day of each row.
func periods(a chat.Answer) []span {
	var out []span
	add := func(start, end string) {
		s, err1 := time.Parse(localLayout, start)
		e, err2 := time.Parse(localLayout, end)
		if err1 == nil && err2 == nil && s.Before(e) {
			out = append(out, span{s, e})
		}
	}
	for _, d := range a.Data {
		add(d.Interpreted.Period.Start, d.Interpreted.Period.End)
		for _, r := range append(d.Rows, d.Totals...) {
			if t, err := time.Parse(localLayout, r.Bucket); err == nil {
				day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
				out = append(out, span{day, day.AddDate(0, 0, 1)})
			}
		}
		for _, n := range d.NewestData {
			if n != nil {
				if t, err := time.Parse(localLayout, *n); err == nil {
					day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
					out = append(out, span{day, day.AddDate(0, 0, 1)})
				}
			}
		}
	}
	return out
}

// misdated lists the dates of the text that fall outside every period of the
// answer's data. An answer without data (declined, or the latest value with
// no period) has nothing to check them against.
func misdated(a chat.Answer) []string {
	ps := periods(a)
	if len(ps) == 0 {
		return nil
	}
	// A date written without its year takes the year of any period.
	var years []int
	for _, p := range ps {
		for _, y := range []int{p.start.Year(), p.end.Add(-time.Minute).Year()} {
			if !slices.Contains(years, y) {
				years = append(years, y)
			}
		}
	}
	within := func(s span) bool {
		for _, p := range ps {
			if s.overlaps(p) {
				return true
			}
		}
		return false
	}
	// ok reports whether every day (or the month, when day is 0) is within a
	// period, for the year given or for some year of the periods.
	ok := func(year string, month int, days ...int) bool {
		ys := years
		if year != "" {
			y, _ := strconv.Atoi(year)
			ys = []int{y}
		}
		for _, y := range ys {
			all := true
			for _, d := range days {
				var s span
				if d == 0 {
					s.start = time.Date(y, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
					s.end = s.start.AddDate(0, 1, 0)
				} else {
					s.start = time.Date(y, time.Month(month), d, 0, 0, 0, 0, time.UTC)
					s.end = s.start.AddDate(0, 0, 1)
					if s.start.Day() != d { // 31 September is no date
						all = false
						break
					}
				}
				if !within(s) {
					all = false
					break
				}
			}
			if all {
				return true
			}
		}
		return false
	}
	atoi := func(s string) int { n, _ := strconv.Atoi(s); return n }
	days := func(first, last string) []int {
		if last == "" {
			return []int{atoi(first)}
		}
		return []int{atoi(first), atoi(last)}
	}
	// instant reports whether a date with its time is within a period or is
	// the end of one (a boundary, written but excluded).
	instant := func(year, month, day, hour, minute string) bool {
		t := time.Date(atoi(year), time.Month(atoi(month)), atoi(day), atoi(hour), atoi(minute), 0, 0, time.UTC)
		for _, p := range ps {
			if !t.Before(p.start) && !t.After(p.end) {
				return true
			}
		}
		return false
	}
	var out []string
	for _, m := range textDate.FindAllStringSubmatch(a.Text, -1) {
		var good bool
		switch {
		case m[4] != "":
			good = instant(m[3], m[2], m[1], m[4], m[5])
		case m[1] != "":
			good = ok(m[3], atoi(m[2]), atoi(m[1]))
		case m[6] != "":
			good = ok(m[9], monthNumber(m[8]), days(m[6], m[7])...)
		case m[10] != "":
			good = ok(m[13], monthNumber(m[10]), days(m[11], m[12])...)
		case m[14] != "":
			good = ok(m[16], monthNumber(m[15]), atoi(m[14]))
		case m[20] != "":
			good = instant(m[19], strconv.Itoa(monthNumber(m[17])), m[18], m[20], m[21])
		case m[17] != "":
			good = ok(m[19], monthNumber(m[17]), atoi(m[18]))
		case m[22] != "":
			good = ok(m[23], monthNumber(m[22]), 0)
		case m[24] != "":
			good = ok(m[25], monthNumber(m[24]), 0)
		}
		if !good {
			out = append(out, m[0])
		}
	}
	return out
}
