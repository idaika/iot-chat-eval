package conversations

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/judge"
	"github.com/idaika/iot-chat-eval/refset"
)

// Flag is a local check that failed on an exchange.
type Flag struct {
	Check  string // place, period, or language
	Detail string
}

func (f Flag) String() string { return f.Check + ": " + f.Detail }

// Checks runs the local checks on an exchange. They need no model and make
// no outside call:
//   - place: a place of the house the question names is in no query;
//   - period: a period word of the question ("ayer", "last week", "los
//     últimos 7 días") is not the period of any query;
//   - language: the answer is in the other language than the question.
//
// A declined answer has no query: only the language is checked.
func Checks(e Exchange, cat judge.Catalog) ([]Flag, error) {
	var out []Flag
	if len(e.Interpreted) > 0 {
		for _, name := range judge.NamedPlaces(cat, e.Question) {
			if !covers(e.Interpreted, name, cat) {
				out = append(out, Flag{"place", fmt.Sprintf("the question names %s; no query includes it", name)})
			}
		}
		local, err := e.Local()
		if err != nil {
			return nil, err
		}
		for _, p := range PeriodWords(e.Question, local) {
			if !hasPeriod(e.Interpreted, p) && slices.ContainsFunc(e.Interpreted, func(in chat.Interpretation) bool { return in.Period.Start != "" }) {
				out = append(out, Flag{"period", fmt.Sprintf("%q is %s; the queries cover %s", p.Words, p.span(), spans(e.Interpreted))})
			}
		}
	}
	if e.Text != "" && refset.WrongLanguage(e.Lang, e.Text) {
		out = append(out, Flag{"language", fmt.Sprintf("the question is in %s, the answer is not", e.Lang)})
	}
	return out, nil
}

// covers reports whether a query includes the place: by name, by its kind,
// or with no place filter. Weather-only queries include no place.
func covers(qs []chat.Interpretation, name string, cat judge.Catalog) bool {
	for _, q := range qs {
		weatherOnly := len(q.Metrics) > 0
		for _, m := range q.Metrics {
			if !cat.Weather(m.Metric) {
				weatherOnly = false
			}
		}
		switch {
		case weatherOnly:
		case slices.Contains(q.Locations, name):
			return true
		case len(q.Locations) == 0 && (len(q.LocationKinds) == 0 || slices.Contains(q.LocationKinds, cat.Kind(name))):
			return true
		}
	}
	return false
}

// Period is a period word of a question and the local days it means:
// Start included, End excluded.
type Period struct {
	Words      string
	Start, End time.Time
}

func (p Period) span() string {
	if p.End.Equal(p.Start.AddDate(0, 0, 1)) {
		return p.Start.Format("2006-01-02")
	}
	return p.Start.Format("2006-01-02") + " to " + p.End.AddDate(0, 0, -1).Format("2006-01-02")
}

var (
	beforeYesterdayRE = regexp.MustCompile(`\b(anteayer|antes de ayer|the day before yesterday)\b`)
	yesterdayRE       = regexp.MustCompile(`\b(ayer|yesterday)\b`)
	todayRE           = regexp.MustCompile(`\b(hoy|today)\b`)
	lastWeekRE        = regexp.MustCompile(`\b(la semana pasada|last week)\b`)
	lastMonthRE       = regexp.MustCompile(`\b(el mes pasado|last month)\b`)
	lastDaysRE        = regexp.MustCompile(`\b(?:los ultimos|las ultimas|ultimos|the last|the past|last|past) (\d+|[a-z]+) (?:dias|days)\b`)
	numberWords       = map[string]int{"dos": 2, "two": 2, "tres": 3, "three": 3, "cuatro": 4, "four": 4, "cinco": 5,
		"five": 5, "seis": 6, "six": 6, "siete": 7, "seven": 7, "diez": 10, "ten": 10, "catorce": 14,
		"fourteen": 14, "treinta": 30, "thirty": 30}
)

// PeriodWords finds the period words of a question, read at the local time
// it was asked, as the chat reads them: yesterday, today, last week (Monday
// to Sunday of the week before), last month (the calendar month before),
// and the last N days (N days ending today, today included).
func PeriodWords(question string, asked time.Time) []Period {
	q := judge.Fold(question)
	c := judge.CalendarAt(asked)
	var out []Period
	add := func(re *regexp.Regexp, s judge.Span) {
		if w := re.FindString(q); w != "" {
			out = append(out, Period{w, s.Start, s.End})
			q = re.ReplaceAllString(q, " ")
		}
	}
	add(beforeYesterdayRE, c.BeforeYesterday)
	add(yesterdayRE, c.Yesterday)
	add(todayRE, c.Today)
	add(lastWeekRE, c.LastWeek)
	add(lastMonthRE, c.LastMonth)
	if s := lastDaysRE.FindStringSubmatch(q); s != nil {
		n, err := strconv.Atoi(s[1])
		if err != nil {
			n = numberWords[s[1]]
		}
		if n > 0 {
			d := c.LastDays(n)
			out = append(out, Period{s[0], d.Start, d.End})
		}
	}
	return out
}

func localDay(s string) (string, bool) {
	d, t, _ := strings.Cut(s, "T")
	return d, t == "" || t == "00:00" || t == "00:00:00"
}

// hasPeriod reports whether a query covers exactly the period's days.
func hasPeriod(qs []chat.Interpretation, p Period) bool {
	for _, q := range qs {
		s, ok1 := localDay(q.Period.Start)
		e, ok2 := localDay(q.Period.End)
		if ok1 && ok2 && s == p.Start.Format("2006-01-02") && e == p.End.Format("2006-01-02") {
			return true
		}
	}
	return false
}

func spans(qs []chat.Interpretation) string {
	var out []string
	for _, q := range qs {
		if q.Period.Start == "" {
			continue
		}
		s, _ := localDay(q.Period.Start)
		e, _ := localDay(q.Period.End)
		if t, err := time.Parse("2006-01-02", e); err == nil {
			e = t.AddDate(0, 0, -1).Format("2006-01-02")
		}
		w := s + " to " + e
		if s == e {
			w = s
		}
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return strings.Join(out, ", ")
}
