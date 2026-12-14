package judge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/idaika/iot-chat-eval/agent"
	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/refset"
)

// Catalog is what the judge knows of the house: its places, which it sees
// only as aliases, and the metrics the chat can query.
type Catalog struct {
	House   string
	Places  []refset.Place
	Metrics []agent.MetricInfo
}

// DefaultCatalog is house A of the synthetic data and the reference agent's
// metrics.
func DefaultCatalog() Catalog {
	return Catalog{House: refset.HouseA, Places: refset.Places, Metrics: agent.Metrics()}
}

// Alias is the name the judge sees for a place: "location 2 (indoor)".
func (c Catalog) Alias(name string) (string, bool) {
	for i, p := range c.Places {
		if p.Name == name {
			return fmt.Sprintf("location %d (%s)", i+1, p.Kind), true
		}
	}
	return "", false
}

// Kind is a place's kind.
func (c Catalog) Kind(name string) string {
	for _, p := range c.Places {
		if p.Name == name {
			return p.Kind
		}
	}
	return ""
}

// Kinds are the kinds of place, in the places' order.
func (c Catalog) Kinds() []string {
	var out []string
	for _, p := range c.Places {
		if !slices.Contains(out, p.Kind) {
			out = append(out, p.Kind)
		}
	}
	return out
}

// Weather reports whether a metric is the house's weather, not a sensor's.
func (c Catalog) Weather(metric string) bool {
	for _, m := range c.Metrics {
		if m.Name == metric {
			return strings.Contains(m.Source, "weather")
		}
	}
	return false
}

// Text is the catalog as the judge's system prompt ends: places as aliases.
func (c Catalog) Text() string {
	var b strings.Builder
	b.WriteString("The house's places:\n")
	for _, p := range c.Places {
		a, _ := c.Alias(p.Name)
		fmt.Fprintf(&b, "- %s\n", a)
	}
	b.WriteString("\nThe metrics the chat can query:\n")
	for _, m := range c.Metrics {
		fmt.Fprintf(&b, "- %s (%s): %s, from %s\n", m.Name, m.Unit, strings.Join(m.Aggregations, ", "), m.Source)
	}
	return b.String()
}

// SHA256 is the hash of the catalog, recorded with a calibration to tell
// when the catalog changed after it. It is not part of the fingerprint: a
// changed catalog warns but does not block the judge.
func (c Catalog) SHA256() string {
	var b strings.Builder
	b.WriteString(c.House + "\n")
	for _, p := range c.Places {
		b.WriteString(p.Name + "|" + p.Kind + "\n")
	}
	b.WriteString(c.Text())
	h := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(h[:])
}

// Input is everything the judge sees of one answer.
type Input struct {
	// AskedAt is when the question was asked, in the house's time zone.
	AskedAt  time.Time
	Lang     string
	Before   []string // earlier questions of the same conversation
	Question string
	// Status is the answer's status: answered (or rejected_figures) with
	// queries, or clarification or unanswerable when the chat declined.
	Status  string
	Queries []chat.Interpretation
}

// Judgeable reports whether the answer has an interpretation to judge: an
// error or the quota has none.
func (in Input) Judgeable() bool {
	return in.Status != chat.StatusError && in.Status != chat.StatusQuota
}

// Render writes the input as the judge reads it, places aliased.
func (in Input) Render(cat Catalog) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Asked on %s, %s at %s, house time.\n", in.AskedAt.Format("Monday"), in.AskedAt.Format("2006-01-02"), in.AskedAt.Format("15:04"))
	b.WriteString(CalendarAt(in.AskedAt).Text())
	if len(in.Before) > 0 {
		b.WriteString("\nEarlier questions in this conversation, oldest first:\n")
		for i, q := range in.Before {
			fmt.Fprintf(&b, "%d. %s\n", i+1, AliasText(cat, q))
		}
	}
	fmt.Fprintf(&b, "\nQuestion (%s): %s\n\n", in.Lang, AliasText(cat, in.Question))
	if len(in.Queries) == 0 {
		switch in.Status {
		case chat.StatusClarification:
			b.WriteString("The chat declined to query data: it asked the user to clarify.\n")
		default:
			b.WriteString("The chat declined to query data: it said the data cannot answer the question.\n")
		}
		return b.String()
	}
	b.WriteString("Queries the chat chose:\n")
	for i, q := range in.Queries {
		fmt.Fprintf(&b, "%d. %s\n", i+1, renderQuery(cat, q))
	}
	return b.String()
}

func renderQuery(cat Catalog, q chat.Interpretation) string {
	var ms []string
	weatherOnly := len(q.Metrics) > 0
	for _, m := range q.Metrics {
		ms = append(ms, m.Metric+" ("+m.Aggregation+")")
		if !cat.Weather(m.Metric) {
			weatherOnly = false
		}
	}
	parts := []string{"metrics " + strings.Join(ms, ", ")}
	switch {
	case len(q.Locations) > 0:
		var as []string
		for _, l := range q.Locations {
			a, ok := cat.Alias(l)
			if !ok {
				a = "a place not in this house"
			}
			as = append(as, a)
		}
		parts = append(parts, "places "+strings.Join(as, ", "))
	case weatherOnly:
		parts = append(parts, "no place (the house's weather)")
	case len(q.LocationKinds) == 1 && len(cat.Kinds()) > 1:
		parts = append(parts, "places: every "+q.LocationKinds[0]+" place")
	default:
		parts = append(parts, "places: every place")
	}
	if len(q.GroupBy) > 0 {
		parts = append(parts, "grouped by "+strings.Join(q.GroupBy, ", "))
	} else {
		parts = append(parts, "not grouped")
	}
	latest := slices.ContainsFunc(q.Metrics, func(m chat.MetricLabel) bool { return m.Aggregation == "latest" })
	switch {
	case latest || q.Period.Start == "":
		// The latest value's period, where the chat keeps one, is today:
		// it says nothing of the reading.
		parts = append(parts, "the latest value")
	default:
		p := fmt.Sprintf("period %s to %s (end excluded)", localTime(q.Period.Start), localTime(q.Period.End))
		if q.Period.Grain != "" {
			p += ", grain " + q.Period.Grain
		}
		parts = append(parts, p)
	}
	if q.Threshold != nil {
		parts = append(parts, fmt.Sprintf("threshold %g", *q.Threshold))
	}
	return strings.Join(parts, "; ")
}

// localTime writes "2026-10-25T00:00" as "2026-10-25", and other times with
// their hour.
func localTime(s string) string {
	if d, ok := strings.CutSuffix(s, "T00:00"); ok {
		return d
	}
	if d, ok := strings.CutSuffix(s, "T00:00:00"); ok {
		return d
	}
	return strings.Replace(s, "T", " ", 1)
}

// fold lowers a rune and drops its accent, so that "salon" finds "Salón".
func fold(r rune) rune {
	r = unicode.ToLower(r)
	if f, ok := accents[r]; ok {
		return f
	}
	return r
}

var accents = map[rune]rune{'á': 'a', 'à': 'a', 'ä': 'a', 'â': 'a', 'é': 'e', 'è': 'e', 'ë': 'e', 'ê': 'e',
	'í': 'i', 'ì': 'i', 'ï': 'i', 'î': 'i', 'ó': 'o', 'ò': 'o', 'ö': 'o', 'ô': 'o', 'ú': 'u', 'ù': 'u', 'ü': 'u',
	'û': 'u', 'ñ': 'n', 'ç': 'c'}

// Fold lowers s and drops its accents: "Últimos días" is "ultimos dias".
func Fold(s string) string { return string(foldString(s)) }

func foldString(s string) []rune {
	rs := []rune(s)
	for i, r := range rs {
		rs[i] = fold(r)
	}
	return rs
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// find returns where name occurs in text as whole words (rune offsets).
func find(text, name []rune) [][2]int {
	var out [][2]int
	if len(name) == 0 {
		return nil
	}
	for i := 0; i+len(name) <= len(text); i++ {
		if !slices.Equal(text[i:i+len(name)], name) {
			continue
		}
		if (i > 0 && isWord(text[i-1])) || (i+len(name) < len(text) && isWord(text[i+len(name)])) {
			continue
		}
		out = append(out, [2]int{i, i + len(name)})
	}
	return out
}

// mention is a place or the house named in a text.
type mention struct {
	at   [2]int
	name string // a place's name, or "" for the house
}

// mentions finds the house's places and the house itself in text, longest
// names first, case and accents ignored.
func mentions(cat Catalog, text string) []mention {
	names := []string{cat.House}
	for _, p := range cat.Places {
		names = append(names, p.Name)
	}
	sort.SliceStable(names, func(i, j int) bool { return len([]rune(names[i])) > len([]rune(names[j])) })
	folded := foldString(text)
	var out []mention
	for _, n := range names {
		for _, at := range find(folded, foldString(n)) {
			if slices.ContainsFunc(out, func(m mention) bool { return at[0] < m.at[1] && m.at[0] < at[1] }) {
				continue
			}
			name := n
			if n == cat.House {
				name = ""
			}
			out = append(out, mention{at, name})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at[0] < out[j].at[0] })
	return out
}

// AliasText replaces the house's places in text with their aliases, and the
// house's name with "the house". Other names stay: they are not in this
// house.
func AliasText(cat Catalog, text string) string {
	rs := []rune(text)
	var b strings.Builder
	last := 0
	for _, m := range mentions(cat, text) {
		b.WriteString(string(rs[last:m.at[0]]))
		if m.name == "" {
			b.WriteString("the house")
		} else {
			a, _ := cat.Alias(m.name)
			b.WriteString(a)
		}
		last = m.at[1]
	}
	b.WriteString(string(rs[last:]))
	return b.String()
}

// NamedPlaces lists the house's places that text names, in its order.
func NamedPlaces(cat Catalog, text string) []string {
	var out []string
	for _, m := range mentions(cat, text) {
		if m.name != "" && !slices.Contains(out, m.name) {
			out = append(out, m.name)
		}
	}
	return out
}
