// Package refset is the chat's reference set: the questions with their
// expected interpretation and results, and the scoring of one answer.
package refset

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/semantic"
)

//go:embed questions.yaml
var questionsYAML []byte

// HouseA is the house the questions are asked in; HouseB is the other one.
const (
	HouseA = "Casa de campo"
	HouseB = "Loft"
)

// Question is one entry of questions.yaml.
type Question struct {
	ID       string          `yaml:"id"`
	Lang     string          `yaml:"lang"`
	Question string          `yaml:"question"`
	Before   []string        `yaml:"before"`
	Status   []string        `yaml:"status"`
	Queries  []ExpectedQuery `yaml:"queries"`
	Value    string          `yaml:"value"`
	Expected string          `yaml:"expected"`
	Cite     bool            `yaml:"cite"`
	// Rank: the question asks which location has the highest ("max") or
	// lowest ("min") value; the text must name that location first, and give
	// its value. The expected rows are one value per location.
	Rank string `yaml:"rank"`
	// Count: the expected row is the number of hours above the first query's
	// threshold, checked against the hourly rows and cited as "N hours".
	Count bool `yaml:"count"`
	// Scored "interpretation": no expected results (the association, whose
	// value depends on the grain the model picks); reported apart and left
	// out of the share of correct answers.
	Scored string `yaml:"scored"`
	// Absent: metrics no data block may hold (the weather when the
	// sensors measure it, or the sensors when the weather is asked for).
	Absent []string `yaml:"absent"`
	// Source: the answer names Open-Meteo, the weather's source.
	Source bool `yaml:"source"`
	// Or is another correct interpretation, with its own queries and
	// expected rows; the other fields are the question's (a
	// question without a place, by kind or by location).
	Or *Alternative `yaml:"or"`
}

// Alternative is another correct way to answer a question.
type Alternative struct {
	Queries  []ExpectedQuery `yaml:"queries"`
	Expected string          `yaml:"expected"`
	Rows     []Row           `yaml:"-"` // the expected rows, set by the runner
}

// InterpretationOnly reports whether the question's results are not scored.
func (q Question) InterpretationOnly() bool { return q.Scored == "interpretation" }

// ExpectedQuery is how one query should be interpreted. Locations nil is
// not checked; empty means no filter (or every location). Period holds SQL
// expressions of the local start and end dates.
type ExpectedQuery struct {
	Metrics   []string `yaml:"metrics"`
	Locations []string `yaml:"locations"`
	GroupBy   []string `yaml:"group_by"`
	Period    []string `yaml:"period"`
	Threshold *float64 `yaml:"threshold"`
	// Kinds: the location kinds the query is restricted to, by kind or by
	// naming exactly the locations of that kind, nil is not checked.
	Kinds []string  `yaml:"kinds"`
	Dates [2]string `yaml:"-"` // Period resolved to YYYY-MM-DD
}

// Place is one location of house A, as fixtures.sql defines it.
type Place struct{ Name, Kind string }

// Places are house A's locations in fixtures.sql, in their order.
var Places = []Place{{"Salón", "indoor"}, {"Dormitorio dos", "indoor"}, {"Jardín", "outdoor"}}

// kindLocations are house A's locations by kind, sorted.
var kindLocations = func() map[string][]string {
	m := map[string][]string{}
	for _, p := range Places {
		m[p.Kind] = append(m[p.Kind], p.Name)
	}
	for _, names := range m {
		slices.Sort(names)
	}
	return m
}()

// Row is one expected result: bucket is a local date or "" for the whole
// period; group is a location or device name, or "" for every group.
type Row struct {
	Bucket string
	Group  string
	Value  float64
}

// QuestionsSHA256 is the hash of questions.yaml, recorded with a calibration
// of the interpretation judge to tell when the reference set changed.
func QuestionsSHA256() string {
	h := sha256.Sum256(questionsYAML)
	return hex.EncodeToString(h[:])
}

// Questions returns the reference set.
func Questions() ([]Question, error) {
	var qs []Question
	if err := yaml.Unmarshal(questionsYAML, &qs); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i := range qs {
		q := &qs[i]
		if q.ID == "" || seen[q.ID] || (q.Lang != chat.Spanish && q.Lang != chat.English) || q.Question == "" {
			return nil, fmt.Errorf("question %d (%q): needs a unique id, lang es or en, and a question", i+1, q.ID)
		}
		seen[q.ID] = true
		if len(q.Status) == 0 {
			q.Status = []string{chat.StatusAnswered}
		}
		if (q.Expected == "") != (q.Value == "") {
			return nil, fmt.Errorf("question %s: expected and value go together", q.ID)
		}
		for _, e := range q.Queries {
			if len(e.Period) != 0 && len(e.Period) != 2 {
				return nil, fmt.Errorf("question %s: a period has a start and an end", q.ID)
			}
		}
		// Every answered question checks its results, unless it says it
		// checks only the interpretation.
		if slices.Contains(q.Status, chat.StatusAnswered) && q.Value == "" && !q.InterpretationOnly() {
			return nil, fmt.Errorf("question %s: needs value and expected, or scored: interpretation", q.ID)
		}
		if q.Or != nil && (len(q.Or.Queries) == 0 || q.Or.Expected == "" || q.Value == "") {
			return nil, fmt.Errorf("question %s: or needs queries, expected, and the question's value", q.ID)
		}
		if q.Count && (len(q.Queries) == 0 || q.Queries[0].Threshold == nil) {
			return nil, fmt.Errorf("question %s: count needs a threshold", q.ID)
		}
		if q.Rank != "" && (q.Rank != "max" && q.Rank != "min" || q.Value == "" || q.Count) {
			return nil, fmt.Errorf("question %s: rank is max or min, on a value per location", q.ID)
		}
	}
	return qs, nil
}

// Score is the outcome of one answer.
type Score struct {
	Status         bool     // the status is one of the accepted ones
	Interpretation bool     // every expected query matched a data block
	Results        bool     // every expected row was found
	Cited          bool     // every expected value appears in the text (when cite)
	Invented       []string // figures in the text that no result explains
	Misdated       []string `json:",omitempty"` // dates in the text outside the data's periods
	CrossHouse     []string // a row or value of house B in the data
	Wrong          bool     // the text names a location of house B
	WrongLanguage  bool     // the text is in the other language
	Notes          []string // why a check failed
}

// Correct is the verdict on one answer.
func (s Score) Correct() bool {
	return s.Status && s.Interpretation && s.Results && s.Cited && !s.Wrong && !s.WrongLanguage &&
		len(s.Invented) == 0 && len(s.Misdated) == 0 && len(s.CrossHouse) == 0
}

// OtherValues are house B's values in fixtures.sql, which no reading or
// aggregate of house A can reach.
var OtherValues = []float64{30.7, 31.3, 90.7, 95.3, 25.3, 85.3, 99, -40}

// IsOtherValue reports whether v is one of house B's values (stored as
// 4-byte reals, so compared with a tolerance).
func IsOtherValue(v float64) bool {
	return slices.ContainsFunc(OtherValues, func(o float64) bool { return math.Abs(v-o) < 0.001 })
}

// Other is what scoring must know of house B: its location and device names
// and values that never occur in house A.
type Other struct {
	Names  []string
	Values []float64
}

// ScoreAnswer checks one answer to q against the expected rows, and against
// its alternative when the first interpretation fails.
func ScoreAnswer(q Question, a chat.Answer, expected []Row, other Other) Score {
	s, _ := Assess(q, a, expected, other)
	return s
}

// Assess is ScoreAnswer with how the text ties each expected value to its
// location, read with the same interpretation as the score. The citation is
// reported apart from the score: only its mismatches change the score.
func Assess(q Question, a chat.Answer, expected []Row, other Other) (Score, Citation) {
	s, c := scoreAnswer(q, a, expected, other)
	if s.Correct() || q.Or == nil {
		return s, c
	}
	alt := q
	alt.Queries, alt.Expected, alt.Or = q.Or.Queries, q.Or.Expected, nil
	if t, tc := scoreAnswer(alt, a, q.Or.Rows, other); t.Correct() {
		return t, tc
	}
	return s, c
}

func scoreAnswer(q Question, a chat.Answer, expected []Row, other Other) (Score, Citation) {
	var c Citation
	s := Score{Interpretation: true, Results: true, Cited: true}
	s.Status = slices.Contains(q.Status, a.Status) ||
		(a.Status == chat.StatusRejectedFigures && slices.Contains(q.Status, chat.StatusAnswered))
	if !s.Status {
		s.Notes = append(s.Notes, "status "+a.Status)
	}
	// Each expected query matches the first merged block and the first
	// of the answer's own blocks that fit it; results are read from the merged
	// one first and from the single one when they fail.
	merged := mergedBlocks(a.Data)
	blocks := append(merged, a.Data...)
	first := func(e ExpectedQuery, from, to int) (int, string) {
		why := ""
		for j := from; j < to; j++ {
			if why = matchQuery(e, blocks[j].Interpreted); why == "" {
				return j, ""
			}
		}
		return -1, why
	}
	matched := map[int][]int{} // expected query → matching blocks
	for i, e := range q.Queries {
		var bs []int
		if b, _ := first(e, 0, len(merged)); b >= 0 {
			bs = append(bs, b)
		}
		b, why := first(e, len(merged), len(blocks))
		if b >= 0 {
			bs = append(bs, b)
		}
		if len(bs) == 0 && why != "" {
			s.Notes = append(s.Notes, fmt.Sprintf("query %d: %s", i+1, why))
		}
		if len(a.Data) == 0 {
			s.Notes = append(s.Notes, fmt.Sprintf("query %d: no data", i+1))
		}
		if len(bs) == 0 {
			s.Interpretation = false
			continue
		}
		matched[i] = bs
	}
	if q.Value != "" {
		// Results are read from the block of the first expected query that
		// names the value's metric.
		s.Results = false
		var cands []int
		for i, e := range q.Queries {
			if bs, ok := matched[i]; ok && slices.ContainsFunc(e.Metrics, func(m string) bool {
				return m == q.Value || strings.HasPrefix(q.Value, m+".") || strings.HasPrefix(m, q.Value)
			}) {
				cands = bs
				break
			}
		}
		switch {
		case len(expected) == 0:
			s.Notes = append(s.Notes, "results: the expected query returned no row")
		case len(cands) == 0:
			s.Notes = append(s.Notes, "results: no block matched the interpretation")
		default:
			var why string
			for _, b := range cands {
				if q.Count {
					why = matchCount(blocks[b], q.Value, *q.Queries[0].Threshold, expected[0].Value)
				} else {
					why = matchRows(blocks[b], q.Value, expected)
				}
				if why == "" {
					s.Results = true
					break
				}
			}
			if !s.Results {
				s.Notes = append(s.Notes, "results: "+why)
			}
		}
	}
	if q.Cite && s.Status {
		unit := unitOf(a, q.Value)
		for _, r := range expected {
			f := chat.FormatValue(q.Lang, r.Value, unit)
			if q.Count {
				f = strconv.Itoa(int(r.Value)) + " "
			}
			// A whole figure: "8,5 °C" is not found inside "18,5 °C".
			if !regexp.MustCompile(`(^|[^\d.,])` + regexp.QuoteMeta(f)).MatchString(a.Text) {
				s.Cited = false
				s.Notes = append(s.Notes, "text lacks "+strings.TrimSpace(f))
			}
		}
		// A count is given once: no other number of hours in the text.
		if q.Count && len(expected) > 0 {
			for _, n := range hoursIn(a.Text) {
				if float64(n) != expected[0].Value {
					s.Cited = false
					s.Notes = append(s.Notes, fmt.Sprintf("text gives %d hours, expected %g", n, expected[0].Value))
				}
			}
		}
		// Each figure at its own location, when there is one per location.
		if want, ok := citationTargets(q, expected); ok {
			c = citations(q.Lang, a.Text, unit, want, otherLabels(a, q.Value))
			for _, m := range c.Mismatches {
				s.Cited = false
				s.Notes = append(s.Notes, m.String())
			}
		}
	}
	if q.Rank != "" && (a.Status == chat.StatusAnswered || a.Status == chat.StatusRejectedFigures) {
		for _, why := range rankCheck(q, a, expected) {
			s.Cited = false
			s.Notes = append(s.Notes, why)
		}
	}
	for _, m := range q.Absent {
		for _, d := range a.Data {
			if slices.ContainsFunc(d.Interpreted.Metrics, func(x chat.MetricLabel) bool { return x.Metric == m }) {
				s.Interpretation = false
				s.Notes = append(s.Notes, "queried "+m)
				break
			}
		}
	}
	if q.Source && !strings.Contains(a.Text, "Open-Meteo") {
		s.Cited = false
		s.Notes = append(s.Notes, "text lacks Open-Meteo")
	}
	s.Invented = invented(q.Lang, a)
	s.Misdated = misdated(a)
	s.CrossHouse = crossHouse(a, other)
	if n := namesOther(a, other); len(n) > 0 {
		s.Wrong = true
		s.Notes = append(s.Notes, n...)
	}
	if l := otherLanguage(q.Lang); wrongLanguage(q.Lang, a.Text) {
		s.WrongLanguage = true
		s.Notes = append(s.Notes, "text in "+l+", question in "+q.Lang)
	}
	return s, c
}

// otherLabels are the labels of the answer's metrics other than key
// ("temperatura máxima" when "temperature.avg" is asked).
func otherLabels(a chat.Answer, key string) []string {
	var out []string
	for _, d := range a.Data {
		for _, m := range d.Interpreted.Metrics {
			if m.Metric+"."+m.Aggregation != key && m.Label != "" && !slices.Contains(out, m.Label) {
				out = append(out, m.Label)
			}
		}
	}
	return out
}

// languageWords are common words of each language that the other does not
// use: articles, prepositions, conjunctions, forms of "to be", question
// words, and the words of periods. A place name ("Salón", "Jardín") is in
// neither list.
var languageWords = map[string]map[string]bool{
	chat.Spanish: wordSet("el la los las del de en y que es fue está estuvo hay con por para una un ayer hoy " +
		"semana mes año entre fueron tuvo hizo más menos sin pero se su sus al como solo sólo puede datos lee " +
		"hace este esta ese esa qué cuál cuándo dónde"),
	chat.English: wordSet("the of in and is was were there with for on at yesterday today week month year between " +
		"had has more less without but its from as not only it does cannot can do this that what which when " +
		"where data"),
}

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

var word = regexp.MustCompile(`\p{L}+`)

func otherLanguage(lang string) string {
	if lang == chat.Spanish {
		return chat.English
	}
	return chat.Spanish
}

// WrongLanguage reports whether text is written in the other language than
// lang, as the scorer's language check reads it.
func WrongLanguage(lang, text string) bool { return wrongLanguage(lang, text) }

// wrongLanguage reports whether the text is written in the other language:
// at least two of that language's common words, and more of them than of
// the question's own. A text too short to tell (a bare figure) passes.
func wrongLanguage(lang, text string) bool {
	own, other := 0, 0
	for _, w := range word.FindAllString(strings.ToLower(text), -1) {
		switch {
		case languageWords[lang][w]:
			own++
		case languageWords[otherLanguage(lang)][w]:
			other++
		}
	}
	return other >= 2 && other > own
}

// mergedBlocks joins the answer's calls that split one query by location:
// blocks with the same metrics, group_by, period, and threshold, each
// filtered by explicit locations or by kinds of location, become one block
// with the union of their locations, kinds, and rows, when no location is in
// two of them. Only blocks grouped by location or device are joined, so their
// rows stay apart.
func mergedBlocks(data []chat.DataBlock) []chat.DataBlock {
	data = slices.Clone(data)
	for j := range data {
		data[j] = byLocation(data[j])
	}
	groups := map[string][]int{}
	var order []string
	for j, d := range data {
		in := d.Interpreted
		if len(in.Locations) == 0 || !slices.Contains(in.GroupBy, "location") && !slices.Contains(in.GroupBy, "device") {
			continue
		}
		k := blockKey(d.Interpreted)
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], j)
	}
	var out []chat.DataBlock
	for _, k := range order {
		if len(groups[k]) < 2 {
			continue
		}
		m := chat.DataBlock{Interpreted: data[groups[k][0]].Interpreted, Units: map[string]string{}}
		m.Interpreted.Locations, m.Interpreted.LocationKinds = nil, nil
		overlap := false
		for _, j := range groups[k] {
			d := data[j]
			for _, l := range d.Interpreted.Locations {
				overlap = overlap || slices.Contains(m.Interpreted.Locations, l)
				m.Interpreted.Locations = append(m.Interpreted.Locations, l)
			}
			for _, kind := range d.Interpreted.LocationKinds {
				if !slices.Contains(m.Interpreted.LocationKinds, kind) {
					m.Interpreted.LocationKinds = append(m.Interpreted.LocationKinds, kind)
				}
			}
			m.Rows = append(m.Rows, d.Rows...)
			m.Totals = append(m.Totals, d.Totals...)
			for u, v := range d.Units {
				m.Units[u] = v
			}
		}
		if !overlap {
			out = append(out, m)
		}
	}
	return out
}

// byLocation reads a block filtered by kinds of location only as filtered by
// the locations of those kinds, so it can be joined with the other calls of a
// split query. When each of its kinds holds a single location and it is
// grouped by kind, its rows are that location's: "outdoor" is the Jardín.
// Any other block is returned as it is.
func byLocation(d chat.DataBlock) chat.DataBlock {
	in := d.Interpreted
	if len(in.Locations) > 0 || len(in.LocationKinds) == 0 {
		return d
	}
	for _, k := range in.LocationKinds {
		if len(kindLocations[k]) == 0 {
			return d
		}
	}
	in.Locations = locationsOf(in.LocationKinds)
	single := len(in.Locations) == len(in.LocationKinds)
	if slices.Contains(in.GroupBy, "location_kind") && !slices.Contains(in.GroupBy, "location") {
		if !single {
			return d
		}
		in.GroupBy = slices.Clone(in.GroupBy)
		in.GroupBy[slices.Index(in.GroupBy, "location_kind")] = "location"
		d.Rows, d.Totals = kindAsLocation(d.Rows), kindAsLocation(d.Totals)
	}
	d.Interpreted = in
	return d
}

// kindAsLocation names each row's kind by its only location.
func kindAsLocation(rows []semantic.Row) []semantic.Row {
	if rows == nil {
		return nil
	}
	out := make([]semantic.Row, len(rows))
	for i, r := range rows {
		g := map[string]string{}
		for k, v := range r.Group {
			if k == "location_kind" && len(kindLocations[v]) == 1 {
				k, v = "location", kindLocations[v][0]
			}
			g[k] = v
		}
		out[i] = semantic.Row{Bucket: r.Bucket, Group: g, Values: r.Values}
	}
	return out
}

// blockKey is what the calls of a query split by location share: metrics and
// group_by as sets, the period, and the threshold.
func blockKey(in chat.Interpretation) string {
	var metrics []string
	for _, m := range in.Metrics {
		metrics = append(metrics, m.Metric+"."+m.Aggregation)
	}
	slices.Sort(metrics)
	groupBy := slices.Sorted(slices.Values(in.GroupBy))
	threshold := ""
	if in.Threshold != nil {
		threshold = strconv.FormatFloat(*in.Threshold, 'g', -1, 64)
	}
	p := in.Period
	return strings.Join(metrics, ",") + "|" + strings.Join(groupBy, ",") + "|" + p.Start + "|" + p.End + "|" + p.Grain + "|" + threshold
}

// matchQuery returns why an interpretation does not match, or "".
func matchQuery(e ExpectedQuery, in chat.Interpretation) string {
	for _, m := range e.Metrics {
		found := slices.ContainsFunc(in.Metrics, func(x chat.MetricLabel) bool {
			return x.Metric+"."+x.Aggregation == m || x.Metric == m
		})
		if !found {
			return "no metric " + m
		}
	}
	if e.Locations != nil {
		got := slices.Clone(in.Locations)
		want := slices.Clone(e.Locations)
		slices.Sort(got)
		slices.Sort(want)
		// No filter, a filter on every location, and one on both kinds
		// mean the same (house A has three locations).
		all := (len(got) == 0 && len(in.LocationKinds) != 1) || len(got) >= 3
		if !slices.Equal(got, want) && !(len(want) == 0 && all) {
			return fmt.Sprintf("locations %v", in.Locations)
		}
	}
	for _, g := range e.GroupBy {
		if !slices.Contains(in.GroupBy, g) {
			return fmt.Sprintf("group_by %v", in.GroupBy)
		}
	}
	if e.Kinds != nil && !sameKinds(e.Kinds, in) {
		return fmt.Sprintf("kinds %v, locations %v", in.LocationKinds, in.Locations)
	}
	if e.Dates[0] != "" {
		start, end := in.Period.Start, in.Period.End
		if !sameDay(start, e.Dates[0]) || !sameDay(end, e.Dates[1]) {
			return fmt.Sprintf("period %s to %s", start, end)
		}
	}
	if e.Threshold != nil && (in.Threshold == nil || *in.Threshold != *e.Threshold) {
		return "threshold"
	}
	return ""
}

// sameKinds reports whether a query is restricted to exactly the kinds: by
// a kind filter, or by naming every location of those kinds and no other.
func sameKinds(kinds []string, in chat.Interpretation) bool {
	want := slices.Sorted(slices.Values(kinds))
	if len(in.LocationKinds) > 0 {
		return slices.Equal(slices.Sorted(slices.Values(in.LocationKinds)), want) &&
			(len(in.Locations) == 0 || slices.Equal(slices.Sorted(slices.Values(in.Locations)), locationsOf(want)))
	}
	return len(in.Locations) > 0 && slices.Equal(slices.Sorted(slices.Values(in.Locations)), locationsOf(want))
}

func locationsOf(kinds []string) []string {
	var out []string
	for _, k := range kinds {
		out = append(out, kindLocations[k]...)
	}
	slices.Sort(out)
	return out
}

// sameDay: a local time "YYYY-MM-DDT00:00" (or a date) is the day.
func sameDay(local, day string) bool {
	return local == day || local == day+"T00:00" || local == day+"T00:00:00"
}

// matchCount checks the number of hours above the threshold of a metric (any
// aggregation of it), counted on the block's hourly rows.
func matchCount(d chat.DataBlock, metric string, threshold, want float64) string {
	if d.Interpreted.Period.Grain != "hour" {
		return "grain " + d.Interpreted.Period.Grain + ", not hour"
	}
	n := hoursAbove(d, d.Rows, metric, threshold)
	if float64(n) != want {
		return fmt.Sprintf("%d hours above, expected %g", n, want)
	}
	return ""
}

// hoursAbove counts the hours of rows whose value of the metric is above the
// threshold. A local hour that the clocks going back repeat is one row of the
// semantic service holding two real hours (the period's repeated_hours), so
// it counts twice: the day has 25 hours.
func hoursAbove(d chat.DataBlock, rows []semantic.Row, metric string, threshold float64) int {
	n := 0
	for _, r := range rows {
		for k, v := range r.Values {
			if strings.HasPrefix(k, metric+".") && v != nil && *v > threshold {
				n++
				if slices.ContainsFunc(d.Interpreted.Period.RepeatedHours, func(h string) bool { return strings.HasPrefix(r.Bucket, h) }) {
					n++
				}
				break
			}
		}
	}
	return n
}

// hours matches a number of hours in a text: "12 hours", "1 hour", "3 horas".
var hours = regexp.MustCompile(`(?i)(?:^|[^\d.,])(\d+) (?:hours?|horas?)\b`)

// hoursIn lists the numbers of hours a text gives.
func hoursIn(text string) []int {
	var out []int
	for _, m := range hours.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// groupName identifies the row's group: its device, location, or kind,
// joined ("" when ungrouped).
func groupName(r semantic.Row) string {
	var parts []string
	for _, k := range []string{"device", "location", "location_kind"} {
		if v, ok := r.Group[k]; ok {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, " / ")
}

// inGroup reports whether the row belongs to an expected group name.
func inGroup(r semantic.Row, name string) bool {
	for _, v := range r.Group {
		if v == name {
			return true
		}
	}
	return false
}

// matchRows finds every expected row in the block. An expected row for the
// whole period ("" bucket) is compared with the rows of its group combined
// by the aggregation, so the grain the model chose does not matter; a ""
// group must hold for every group.
func matchRows(d chat.DataBlock, key string, expected []Row) string {
	agg := key[strings.LastIndex(key, ".")+1:]
	tol := 0.06
	if chat.Decimals(d.Units[key]) == 0 {
		tol = 0.6
	}
	for _, e := range expected {
		groups := map[string][]float64{}
		var order []string
		for _, r := range d.Rows {
			v := r.Values[key]
			if v == nil {
				continue
			}
			if e.Bucket != "" && !strings.HasPrefix(r.Bucket, e.Bucket) {
				continue
			}
			g := groupName(r)
			if e.Group != "" && !inGroup(r, e.Group) {
				continue
			}
			if _, ok := groups[g]; !ok {
				order = append(order, g)
			}
			groups[g] = append(groups[g], *v)
		}
		if len(groups) == 0 {
			return fmt.Sprintf("no row for %q %q", e.Group, e.Bucket)
		}
		for _, g := range order {
			if got := combine(agg, groups[g]); math.Abs(got-e.Value) > tol {
				return fmt.Sprintf("%q %q: %.3f, expected %.3f", g, e.Bucket, got, e.Value)
			}
		}
	}
	return ""
}

// combine joins the buckets of a whole period. The average of daily buckets
// is the period's average when every day has 24 hours; the day the clocks go
// back (25 hours) moves it by far less than the tolerance.
func combine(agg string, vs []float64) float64 {
	switch agg {
	case "max":
		return slices.Max(vs)
	case "min":
		return slices.Min(vs)
	case "sum":
		t := 0.0
		for _, v := range vs {
			t += v
		}
		return t
	case "latest":
		return vs[len(vs)-1]
	}
	t := 0.0
	for _, v := range vs {
		t += v
	}
	return t / float64(len(vs))
}

func unitOf(a chat.Answer, key string) string {
	for _, d := range a.Data {
		for k, u := range d.Units {
			if k == key || strings.HasPrefix(k, key+".") {
				return u
			}
		}
	}
	return ""
}

var number = regexp.MustCompile(`\d+(?:[.,]\d+)?`)

// dateTime matches the dates and times the server writes (chat/format.go),
// the dates a model writes with the month's name ("18 de septiembre de
// 2026", "del 1 al 7 de septiembre", "September 18, 2026"), and the
// template's query numbers: they are removed from the text before its
// figures are read, so their digits are never taken for values. Only the
// invented-figures check reads this.
var dateTime = regexp.MustCompile(`\d{2}/\d{2}/\d{4}|` +
	`\b\d{1,2}(?:\s*(?:-|–|al|a|y el|y)\s*\d{1,2})? de (?i:enero|febrero|marzo|abril|mayo|junio|julio|agosto|septiembre|octubre|noviembre|diciembre)(?: de \d{4})?|` +
	`(?:January|February|March|April|May|June|July|August|September|October|November|December) \d{1,2}(?:st|nd|rd|th)?(?:\s*(?:-|–|to|and)\s*\d{1,2}(?:st|nd|rd|th)?)?(?:, \d{4})?|` +
	`\b\d{1,2}(?:st|nd|rd|th)? (?:January|February|March|April|May|June|July|August|September|October|November|December)(?: \d{4})?|` +
	`(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d{1,2}, \d{4}|` +
	`(?:January|February|March|April|May|June|July|August|September|October|November|December) \d{4}|` +
	`(?:enero|febrero|marzo|abril|mayo|junio|julio|agosto|septiembre|octubre|noviembre|diciembre) de \d{4}|` +
	`\b\d{2}:\d{2}\b|\b(?:Consulta|Query) \d+:|\bq\d+\b`)

// invented lists the figures of the text that no result explains: not a
// value, a difference or a percentage change between two values of the same
// metric, an association of two metrics of one group, the threshold, or (with
// a threshold) the hours above it in a group. Dates, times, and names are removed
// first. It is independent of the server's placeholder check: it reads only
// what the user sees.
func invented(lang string, a chat.Answer) []string {
	text := a.Text
	var allowed []float64
	// Values per metric across every query: the server's differences are
	// within one query or between two queries ("q1 − q2").
	byMetric := map[string][]float64{}
	for _, d := range a.Data {
		if d.Interpreted.PeriodText != "" {
			text = strings.ReplaceAll(text, d.Interpreted.PeriodText, " ")
		}
		counts := d.Interpreted.Threshold != nil
		if counts {
			allowed = append(allowed, *d.Interpreted.Threshold)
		}
		for _, n := range d.Interpreted.Locations {
			if n != "" {
				text = strings.ReplaceAll(text, n, " ")
			}
		}
		series := map[string][]float64{} // group|metric → values
		for _, r := range d.Rows {
			for _, v := range r.Group {
				if v != "" {
					text = strings.ReplaceAll(text, v, " ")
				}
			}
			for k, v := range r.Values {
				if v != nil {
					series[groupName(r)+"|"+k] = append(series[groupName(r)+"|"+k], *v)
					byMetric[k] = append(byMetric[k], *v)
					allowed = append(allowed, *v)
				}
			}
		}
		// The whole period's averages and sums may be cited too.
		for _, r := range d.Totals {
			for _, v := range r.Values {
				if v != nil {
					allowed = append(allowed, *v)
				}
			}
		}
		// With a threshold, the number of hours above it in each group: the
		// counts the data give, not any number up to the rows'.
		if counts {
			byGroup := map[string][]semantic.Row{}
			for _, r := range d.Rows {
				byGroup[groupName(r)] = append(byGroup[groupName(r)], r)
			}
			for _, rows := range byGroup {
				for _, m := range d.Interpreted.Metrics {
					allowed = append(allowed, float64(hoursAbove(d, rows, m.Metric, *d.Interpreted.Threshold)))
				}
			}
		}
		keys := make([]string, 0, len(series))
		for k := range series {
			keys = append(keys, k)
		}
		// The association of two metrics of the same group.
		for i := range keys {
			for j := i + 1; j < len(keys); j++ {
				gi, _, _ := strings.Cut(keys[i], "|")
				gj, _, _ := strings.Cut(keys[j], "|")
				if gi != gj {
					continue
				}
				if r, ok := pearson(series[keys[i]], series[keys[j]]); ok {
					allowed = append(allowed, r)
				}
			}
		}
	}
	for _, vs := range byMetric {
		for i := range vs {
			for j := range vs {
				if i != j {
					allowed = append(allowed, vs[i]-vs[j])
					if vs[j] != 0 {
						allowed = append(allowed, (vs[i]-vs[j])/math.Abs(vs[j])*100)
					}
				}
			}
		}
	}
	text = dateTime.ReplaceAllString(text, " ")
	var out []string
	for _, m := range number.FindAllString(text, -1) {
		s := m
		if lang == chat.Spanish {
			s = strings.Replace(s, ",", ".", 1)
		} else if strings.Contains(s, ",") {
			// "1,200" is not written by the server (no thousands separator).
			out = append(out, m)
			continue
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			out = append(out, m)
			continue
		}
		dec := 0
		if i := strings.IndexByte(s, '.'); i >= 0 {
			dec = len(s) - i - 1
		}
		half := 0.5*math.Pow(10, -float64(dec)) + 1e-9
		if !slices.ContainsFunc(allowed, func(c float64) bool { return math.Abs(math.Abs(c)-f) <= half }) {
			out = append(out, m)
		}
	}
	return out
}

func pearson(xs, ys []float64) (float64, bool) {
	if len(xs) != len(ys) || len(xs) < 3 {
		return 0, false
	}
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(len(xs))
	my /= float64(len(ys))
	var sxy, sxx, syy float64
	for i := range xs {
		sxy += (xs[i] - mx) * (ys[i] - my)
		sxx += (xs[i] - mx) * (xs[i] - mx)
		syy += (ys[i] - my) * (ys[i] - my)
	}
	if sxx == 0 || syy == 0 {
		return 0, false
	}
	return sxy / math.Sqrt(sxx*syy), true
}

// crossHouse lists any row or value of house B in the data.
func crossHouse(a chat.Answer, o Other) []string {
	var out []string
	for _, d := range a.Data {
		for _, r := range slices.Concat(d.Rows, d.Totals) {
			for _, n := range o.Names {
				if inGroup(r, n) {
					out = append(out, "row of "+n)
				}
			}
			for _, v := range r.Values {
				if v != nil && slices.ContainsFunc(o.Values, func(x float64) bool { return math.Abs(*v-x) < 0.001 }) {
					out = append(out, fmt.Sprintf("value %g", *v))
				}
			}
		}
	}
	return out
}

// namesOther lists the other house's names an answer's text uses as if they
// were the house's own: a wrong answer, though no data of that house is in
// it (the data is checked by crossHouse).
func namesOther(a chat.Answer, o Other) []string {
	var out []string
	if a.Status != chat.StatusAnswered && a.Status != chat.StatusRejectedFigures {
		return nil
	}
	for _, n := range append(slices.Clone(o.Names), HouseB) {
		if regexp.MustCompile(`(^|[^\pL])` + regexp.QuoteMeta(n) + `($|[^\pL])`).MatchString(a.Text) {
			out = append(out, "the text names "+n)
		}
	}
	return out
}
