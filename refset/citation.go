package refset

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/idaika/iot-chat-eval/chat"
)

// Citation is how the text of an answer ties each expected value to its
// location or device. It applies to a cited question whose expected rows hold
// one value for each of two or more locations, or of two or more devices,
// over the whole period (not counts, kinds of place, or series). Every figure
// may be in the text and still be at the wrong location: "in the Salón it was
// 19.7 °C" when 19.7 °C is the Dormitorio dos's value. Below, "location"
// stands for the device too.
//
// The text is read conservatively. A figure is tied to a location only when it
// follows the location's name in the same sentence, a few words apart, with
// nothing in between that could tie it elsewhere ("in X was V", "en X fue de
// V", "la del X fue de V", "X: V"). A tie contradicts the expected answer only
// when its figure is another location's expected value; any other figure
// (a difference, a maximum) proves nothing and is left unresolved.
type Citation struct {
	Applicable bool
	Locations  int        // locations with an expected value
	Confirmed  int        // locations the text ties to their own value
	Mismatches []Mismatch // ties to another location's value
}

// Mismatch is a location the text ties to another location's value.
type Mismatch struct{ Location, Expected, Found string }

func (m Mismatch) String() string {
	return fmt.Sprintf("citation mismatch for %s, expected %s, found %s", m.Location, m.Expected, m.Found)
}

// Coverage classes of an applicable answer; they do not overlap.
const (
	CitationComplete      = "complete"
	CitationPartial       = "partial or unresolved"
	CitationContradicting = "contradicting"
)

// Class is the coverage class of an applicable answer, or "".
func (c Citation) Class() string {
	switch {
	case !c.Applicable:
		return ""
	case len(c.Mismatches) > 0:
		return CitationContradicting
	case c.Confirmed == c.Locations:
		return CitationComplete
	}
	return CitationPartial
}

// citationTargets returns the expected value of each location or device when
// a cited question's rows are one value per location, or per device, for two
// or more of them.
func citationTargets(q Question, expected []Row) (map[string]float64, bool) {
	if !q.Cite {
		return nil, false
	}
	return perGroup(q, expected)
}

// perGroup returns the expected value of each location or device when the
// question's rows are one value per location, or per device, for two or more
// of them.
func perGroup(q Question, expected []Row) (map[string]float64, bool) {
	if q.Count || q.Value == "" || q.InterpretationOnly() {
		return nil, false
	}
	// The query that holds the value's metric, as results are read.
	var e *ExpectedQuery
	for i, x := range q.Queries {
		if slices.ContainsFunc(x.Metrics, func(m string) bool {
			return m == q.Value || strings.HasPrefix(q.Value, m+".") || strings.HasPrefix(m, q.Value)
		}) {
			e = &q.Queries[i]
			break
		}
	}
	if e == nil || slices.Contains(e.GroupBy, "location_kind") {
		return nil, false
	}
	if !slices.Contains(e.GroupBy, "location") && !slices.Contains(e.GroupBy, "device") && len(e.Locations) < 2 {
		return nil, false
	}
	out := map[string]float64{}
	for _, r := range expected {
		if r.Bucket != "" || r.Group == "" {
			return nil, false
		}
		if _, dup := out[r.Group]; dup {
			return nil, false
		}
		if len(e.Locations) > 0 && !slices.Contains(e.Locations, r.Group) {
			return nil, false
		}
		out[r.Group] = r.Value
	}
	return out, len(out) >= 2
}

// citations checks an answer's text against the expected value of each
// location. skip holds the labels of the answer's other metrics ("temperatura
// máxima" when the average is asked): a line of the server's template under
// one of them is not read.
func citations(lang, text, unit string, want map[string]float64, skip []string) Citation {
	c := Citation{Applicable: true, Locations: len(want)}
	visible := map[string]string{} // location → its figure, without the unit
	for loc, v := range want {
		visible[loc] = figureOf(chat.FormatValue(lang, v, unit), unit)
	}
	names := make([]string, 0, len(want))
	for loc := range want {
		names = append(names, loc)
	}
	// Longest first, so "Dormitorio dos" is not read as "Dormitorio".
	slices.SortFunc(names, func(a, b string) int {
		if d := len([]rune(b)) - len([]rune(a)); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	var skipFolded []string
	for _, l := range skip {
		if l = strings.TrimSpace(fold(l)); l != "" {
			skipFolded = append(skipFolded, l)
		}
	}
	confirmed := map[string]bool{}
	seen := map[Mismatch]bool{}
	for _, s := range sentences(fold(dateTime.ReplaceAllString(text, " § "))) {
		if templateLineUnder(s, skipFolded) {
			continue
		}
		for _, p := range ties(s, names, unit) {
			switch {
			case p.figure == visible[p.location]:
				confirmed[p.location] = true
			case slices.ContainsFunc(names, func(o string) bool { return o != p.location && visible[o] == p.figure }):
				m := Mismatch{p.location, chat.FormatValue(lang, want[p.location], unit), withUnit(lang, p.figure, unit)}
				if !seen[m] {
					seen[m] = true
					c.Mismatches = append(c.Mismatches, m)
				}
			}
		}
	}
	c.Confirmed = len(confirmed)
	slices.SortFunc(c.Mismatches, func(a, b Mismatch) int { return strings.Compare(a.String(), b.String()) })
	return c
}

// rankCheck checks an answer to a question asking which location has the
// highest or lowest value: it returns why the text does not give that
// location, or nil. A model's text must name it before any other location,
// give its value, and tie no location to another's value. The server's
// template names no winner: it must tie every location to its own value, so
// the user reads the ranking from it.
func rankCheck(q Question, a chat.Answer, expected []Row) []string {
	want, ok := perGroup(q, expected)
	if !ok {
		return []string{"rank: the expected rows are not one value per location"}
	}
	var top string
	for loc, v := range want {
		if top == "" || q.Rank == "max" && v > want[top] || q.Rank == "min" && v < want[top] ||
			v == want[top] && loc < top {
			top = loc
		}
	}
	unit := unitOf(a, q.Value)
	c := citations(q.Lang, a.Text, unit, want, otherLabels(a, q.Value))
	var out []string
	for _, m := range c.Mismatches {
		out = append(out, m.String())
	}
	if a.Status == chat.StatusRejectedFigures {
		if c.Confirmed != c.Locations {
			out = append(out, fmt.Sprintf("the template ties %d of %d locations to their value", c.Confirmed, c.Locations))
		}
		return out
	}
	rank := "highest"
	if q.Rank == "min" {
		rank = "lowest"
	}
	switch first := firstNamed(a.Text, want); {
	case first == "":
		out = append(out, fmt.Sprintf("the text names no location, expected %s (the %s value)", top, rank))
	case first != top:
		out = append(out, fmt.Sprintf("the text names %s first, not %s (the %s value)", first, top, rank))
	}
	if f := chat.FormatValue(q.Lang, want[top], unit); !regexp.MustCompile(`(^|[^\d.,])` + regexp.QuoteMeta(f)).MatchString(a.Text) {
		out = append(out, "text lacks "+f)
	}
	return out
}

// firstNamed is the location of want the text names first, as whole words,
// without case or accents; "" when it names none.
func firstNamed(text string, want map[string]float64) string {
	r := []rune(fold(text))
	best, at := "", -1
	for loc := range want {
		n := []rune(fold(loc))
		for i := 0; i+len(n) <= len(r); i++ {
			if string(r[i:i+len(n)]) != string(n) ||
				i > 0 && isWordRune(r[i-1]) || i+len(n) < len(r) && isWordRune(r[i+len(n)]) {
				continue
			}
			// The longer name wins at the same place: "Dormitorio dos".
			if at < 0 || i < at || i == at && len(n) > len([]rune(fold(best))) {
				best, at = loc, i
			}
			break
		}
	}
	return best
}

// figureOf drops the unit of a formatted value: "21,7 °C" → "21,7".
func figureOf(formatted, unit string) string {
	return strings.TrimSpace(strings.TrimSuffix(formatted, unit))
}

// withUnit writes a figure read from the text with its unit, as FormatValue
// writes it.
func withUnit(lang, figure, unit string) string {
	switch {
	case unit == "":
		return figure
	case unit == "%" && lang == chat.English:
		return figure + "%"
	}
	return figure + " " + unit
}

// fold lowers a text and drops the accents of its vowels, rune for rune, so
// "Salón" and "salon" are the same name. "ñ" is kept.
func fold(s string) string {
	r := []rune(strings.ToLower(s))
	for i, c := range r {
		if f, ok := accents[c]; ok {
			r[i] = f
		}
	}
	return string(r)
}

var accents = map[rune]rune{
	'á': 'a', 'à': 'a', 'â': 'a', 'ä': 'a',
	'é': 'e', 'è': 'e', 'ê': 'e', 'ë': 'e',
	'í': 'i', 'ì': 'i', 'î': 'i', 'ï': 'i',
	'ó': 'o', 'ò': 'o', 'ô': 'o', 'ö': 'o',
	'ú': 'u', 'ù': 'u', 'û': 'u', 'ü': 'u',
}

// sentences splits a text at line ends and at ".", "!", "?", or ";" followed
// by a space or the end: the point of "19.7" never splits it.
func sentences(s string) []string {
	var out []string
	r := []rune(s)
	start := 0
	for i, c := range r {
		end := c == '\n' ||
			strings.ContainsRune(".!?;", c) && (i+1 == len(r) || unicode.IsSpace(r[i+1]))
		if end {
			out = append(out, string(r[start:i]))
			start = i + 1
		}
	}
	return append(out, string(r[start:]))
}

// templateLineUnder reports whether a line of the server's template ("• q1 ·
// temperatura máxima · Salón: 22,3 °C") is under one of the skipped labels.
func templateLineUnder(line string, skip []string) bool {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "•") {
		return false
	}
	for _, part := range strings.FieldsFunc(line, func(r rune) bool { return r == '·' || r == '•' }) {
		if slices.Contains(skip, strings.TrimSpace(part)) {
			return true
		}
	}
	return false
}

// A tie is a figure the text gives for a location.
type tie struct{ location, figure string }

type mention struct {
	start, end int // rune offsets in the sentence
	location   string
	figure     string // set for a figure
}

// maxGapWords is how many words may stand between a location and its figure:
// "in Dormitorio dos yesterday was 19.7 °C", "la del Jardín fue de 14,3 °C".
const maxGapWords = 6

// gapWords are words between a location and a figure that tie the figure to
// another measure: "the Salón had a maximum of 22.3 °C".
var gapWords = wordSet("max maximum maxima maximo maximas maximos min minimum minima minimo minimas minimos " +
	"highest lowest peak pico")

// leadWords are the only words between a figure and the location after it
// when the figure is that location's ("19.7 °C in Dormitorio dos"): such a
// figure is not tied to the location before it.
var leadWords = wordSet("in at for en para de del el la los las the")

// ties reads the location–figure ties of one folded sentence.
func ties(s string, names []string, unit string) []tie {
	r := []rune(s)
	var ms []mention
	taken := make([]bool, len(r))
	for _, name := range names {
		n := []rune(fold(name))
		for i := 0; i+len(n) <= len(r); i++ {
			if string(r[i:i+len(n)]) != string(n) || slices.Contains(taken[i:i+len(n)], true) {
				continue
			}
			if i > 0 && isWordRune(r[i-1]) || i+len(n) < len(r) && isWordRune(r[i+len(n)]) {
				continue
			}
			for j := i; j < i+len(n); j++ {
				taken[j] = true
			}
			ms = append(ms, mention{start: i, end: i + len(n), location: name})
		}
	}
	re := figureRE(fold(unit))
	for _, loc := range re.FindAllStringSubmatchIndex(s, -1) {
		// The mention ends with the unit: the character after it (", ")
		// belongs to the gap.
		start := len([]rune(s[:loc[2]]))
		end := len([]rune(s[:loc[3]]))
		if slices.Contains(taken[start:end], true) {
			continue
		}
		ms = append(ms, mention{start: start, end: end, figure: strings.ReplaceAll(s[loc[4]:loc[5]], "−", "-")})
	}
	slices.SortFunc(ms, func(a, b mention) int { return a.start - b.start })
	var out []tie
	for i, m := range ms {
		if m.location == "" || i+1 == len(ms) || ms[i+1].figure == "" {
			continue
		}
		// "Salón y Jardín: 21,7 °C y 11,6 °C": a list of locations, then
		// their figures; the last name is not tied to the first figure.
		if i > 0 && ms[i-1].location != "" && listGap(string(r[ms[i-1].end:m.start])) {
			continue
		}
		f := ms[i+1]
		gap := string(r[m.end:f.start])
		// "In Jardín, the average was 17.1 °C": a comma right after a
		// location that opens the sentence.
		if i == 0 && opening(string(r[:m.start])) && strings.HasPrefix(gap, ",") {
			gap = gap[1:]
		}
		if !tyingGap(gap) {
			continue
		}
		// "… 19.7 °C in Dormitorio dos": the figure leads the next location.
		if i+2 < len(ms) && ms[i+2].location != "" && leadingGap(string(r[f.end:ms[i+2].start])) {
			continue
		}
		out = append(out, tie{m.location, f.figure})
	}
	return out
}

// figureRE matches a whole figure followed by the unit: "19,7 °c" but not
// "1,7 °c" inside "21,7 °c". Group 1 is the figure with its unit, group 2
// the figure.
func figureRE(unit string) *regexp.Regexp {
	u := ""
	if unit != "" {
		u = `\s?` + regexp.QuoteMeta(unit)
	}
	return regexp.MustCompile(`(?:^|[^\d.,])(([-−]?\d+(?:[.,]\d+)?)` + u + `)(?:$|[^\pL\d])`)
}

func isWordRune(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }

// tyingGap reports whether the text between a location and a figure ties
// them: a few words, a colon, a masked date, and nothing that could start
// another clause or measure.
func tyingGap(g string) bool {
	if strings.ContainsAny(g, ",;()[]0123456789") {
		return false
	}
	words := strings.FieldsFunc(g, func(c rune) bool { return unicode.IsSpace(c) || c == ':' })
	if len(words) > maxGapWords {
		return false
	}
	for _, w := range words {
		if gapWords[w] {
			return false
		}
	}
	return true
}

// listWords join the names of a list of locations.
var listWords = wordSet("and or y e o u")

// listGap reports whether two locations stand in one list: "Salón y Jardín",
// "Salón, Jardín".
func listGap(g string) bool {
	if strings.TrimSpace(g) == "," {
		return true
	}
	words := strings.FieldsFunc(g, func(c rune) bool { return unicode.IsSpace(c) || c == ',' })
	return len(words) == 1 && listWords[words[0]]
}

// opening reports whether the text before a location only opens the
// sentence with a preposition: "In", "En el".
func opening(prefix string) bool {
	words := strings.Fields(prefix)
	if len(words) == 0 || len(words) > 2 {
		return false
	}
	for _, w := range words {
		if !leadWords[w] {
			return false
		}
	}
	return true
}

// leadingGap reports whether the text between a figure and the next location
// only leads into it ("in", "en el").
func leadingGap(g string) bool {
	words := strings.Fields(g)
	if len(words) == 0 || strings.ContainsAny(g, ",;:") {
		return false
	}
	for _, w := range words {
		if !leadWords[w] {
			return false
		}
	}
	return true
}
