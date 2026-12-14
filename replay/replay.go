// Package replay scores recorded runs of IoT_B's chat again, offline: the
// answers the agent gave, the expected results frozen from the ground truth
// at the run's clock, and the scorer of package refset.
package replay

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // the runs' clock is read in Europe/Madrid

	"go.yaml.in/yaml/v3"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/refset"
)

// MinCorrect is the gate's share of correct answers.
const MinCorrect = 0.90

// Record is one recorded answer of the agent, with its stored score.
type Record struct {
	ID       string       `json:"id"`
	Run      int          `json:"run"`
	Answer   chat.Answer  `json:"answer"`
	Score    refset.Score `json:"score"`
	Correct  bool         `json:"correct"`
	Tokens   int          `json:"tokens"`
	CostEUR  float64      `json:"cost_eur"`
	ServerMS int          `json:"server_ms"`
}

// Meta describes a recorded run.
type Meta struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// Clock is when the run's data were loaded (UTC); the ground truth is
	// computed at this time.
	Clock string `json:"clock"`
	// RequestFindings is the number of provider requests with data that must
	// not reach the provider, as the run printed it; the requests themselves
	// hold the agent's prompts and are not published.
	ProviderRequests int `json:"provider_requests"`
	RequestFindings  int `json:"request_findings"`
}

// Expected is the ground truth of a run, frozen by `chateval freeze`.
type Expected struct {
	Clock     string                      `json:"clock"`
	Other     Other                       `json:"other"`
	Questions map[string]ExpectedQuestion `json:"questions"`
}

// Other is what scoring must know of house B.
type Other struct {
	Names  []string  `json:"names"`
	Values []float64 `json:"values"`
}

// ExpectedQuestion holds the resolved dates of each expected query (empty
// when the query has no period) and the expected rows.
type ExpectedQuestion struct {
	Dates [][2]string  `json:"dates"`
	Rows  []Row        `json:"rows"`
	Or    *ExpectedAlt `json:"or,omitempty"`
}

// ExpectedAlt is the ground truth of a question's other correct reading.
type ExpectedAlt struct {
	Dates [][2]string `json:"dates"`
	Rows  []Row       `json:"rows"`
}

// Row is one expected row.
type Row struct {
	Bucket string  `json:"bucket"`
	Group  string  `json:"group"`
	Value  float64 `json:"value"`
}

// FromRefset converts expected rows.
func FromRefset(rs []refset.Row) []Row {
	out := make([]Row, len(rs))
	for i, r := range rs {
		out[i] = Row{r.Bucket, r.Group, r.Value}
	}
	return out
}

func toRefset(rs []Row) []refset.Row {
	if rs == nil {
		return nil
	}
	out := make([]refset.Row, len(rs))
	for i, r := range rs {
		out[i] = refset.Row{Bucket: r.Bucket, Group: r.Group, Value: r.Value}
	}
	return out
}

// Diff lists where two ground truths differ. Rows are compared as sets
// (GROUP BY returns them in no fixed order) and values within 1e-9
// relative: PostgreSQL may sum floats in another order after a reload,
// which moves the last bit (20.712000000000003 or 20.712); the scorer's
// tolerances are far wider.
// sameOther compares house B's names and values as sets: the database
// returns its rows in no fixed order.
func sameOther(a, b Other) bool {
	sorted := func(o Other) Other {
		o.Names, o.Values = slices.Clone(o.Names), slices.Clone(o.Values)
		slices.Sort(o.Names)
		slices.Sort(o.Values)
		return o
	}
	return reflect.DeepEqual(sorted(a), sorted(b))
}

func Diff(a, b Expected) []string {
	var out []string
	if a.Clock != b.Clock {
		out = append(out, fmt.Sprintf("clock %s vs %s", a.Clock, b.Clock))
	}
	if !sameOther(a.Other, b.Other) {
		out = append(out, "other house")
	}
	ids := map[string]bool{}
	for id := range a.Questions {
		ids[id] = true
	}
	for id := range b.Questions {
		ids[id] = true
	}
	keys := make([]string, 0, len(ids))
	for id := range ids {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	for _, id := range keys {
		qa, oka := a.Questions[id]
		qb, okb := b.Questions[id]
		switch {
		case !oka || !okb:
			out = append(out, id+": in one only")
		case !reflect.DeepEqual(qa.Dates, qb.Dates) || !sameRows(qa.Rows, qb.Rows):
			out = append(out, id)
		case (qa.Or == nil) != (qb.Or == nil):
			out = append(out, id+": alternative")
		case qa.Or != nil && (!reflect.DeepEqual(qa.Or.Dates, qb.Or.Dates) || !sameRows(qa.Or.Rows, qb.Or.Rows)):
			out = append(out, id+": alternative")
		}
	}
	return out
}

func sameRows(a, b []Row) bool {
	if len(a) != len(b) {
		return false
	}
	sorted := func(rs []Row) []Row {
		rs = slices.Clone(rs)
		sort.Slice(rs, func(i, j int) bool {
			if rs[i].Bucket != rs[j].Bucket {
				return rs[i].Bucket < rs[j].Bucket
			}
			return rs[i].Group < rs[j].Group
		})
		return rs
	}
	a, b = sorted(a), sorted(b)
	for i := range a {
		if a[i].Bucket != b[i].Bucket || a[i].Group != b[i].Group ||
			math.Abs(a[i].Value-b[i].Value) > 1e-9*math.Max(1, math.Abs(a[i].Value)) {
			return false
		}
	}
	return true
}

// Run is a recorded run with its ground truth.
type Run struct {
	Dir      string
	Meta     Meta
	Records  []Record
	Expected Expected
}

// Store makes the scores of rs the run's stored scores and writes
// answers.json.
func (r *Run) Store(rs []Result) error {
	by := map[[2]any]refset.Score{}
	for _, x := range rs {
		by[[2]any{x.Record.ID, x.Record.Run}] = x.Score
	}
	for i, rec := range r.Records {
		if s, ok := by[[2]any{rec.ID, rec.Run}]; ok {
			r.Records[i].Score, r.Records[i].Correct = s, s.Correct()
		}
	}
	return WriteJSON(filepath.Join(r.Dir, "answers.json"), r.Records)
}

// Load reads runs/<name>: meta.json, answers.json, and expected.json.
func Load(dir string) (*Run, error) {
	r := &Run{Dir: dir}
	if err := readJSON(filepath.Join(dir, "meta.json"), &r.Meta); err != nil {
		return nil, err
	}
	if err := readJSON(filepath.Join(dir, "answers.json"), &r.Records); err != nil {
		return nil, err
	}
	if err := readJSON(filepath.Join(dir, "expected.json"), &r.Expected); err != nil {
		return nil, fmt.Errorf("%w (run `chateval freeze -run %s` first)", err, filepath.Base(dir))
	}
	return r, nil
}

// Names lists the runs under root, in name order.
func Names(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, e.Name(), "meta.json")); err == nil {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

func readJSON(p string, v any) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	return nil
}

// WriteJSON writes v indented, with a final newline.
func WriteJSON(p string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, append(b, '\n'), 0o644)
}

// Apply sets the frozen dates of q's queries (and its alternative's) and
// returns its expected rows.
func Apply(q *refset.Question, e ExpectedQuestion) ([]refset.Row, error) {
	if err := setDates(q.Queries, e.Dates); err != nil {
		return nil, fmt.Errorf("question %s: %w", q.ID, err)
	}
	if q.Or != nil {
		if e.Or == nil {
			return nil, fmt.Errorf("question %s: no frozen alternative", q.ID)
		}
		if err := setDates(q.Or.Queries, e.Or.Dates); err != nil {
			return nil, fmt.Errorf("question %s, or: %w", q.ID, err)
		}
		q.Or.Rows = toRefset(e.Or.Rows)
	}
	return toRefset(e.Rows), nil
}

func setDates(qs []refset.ExpectedQuery, dates [][2]string) error {
	if len(dates) != len(qs) {
		return fmt.Errorf("%d frozen periods for %d queries", len(dates), len(qs))
	}
	for i := range qs {
		qs[i].Dates = dates[i]
	}
	return nil
}

// Result is one recorded answer scored again.
type Result struct {
	Record   Record
	Question refset.Question
	Expected []refset.Row
	Score    refset.Score
	// Citation is how the text ties each expected value to its location. It
	// is not part of the stored score.
	Citation refset.Citation
	// Same: the score equals the stored one, field by field.
	Same bool
}

// Rescore scores every record of the selected questions again. It returns
// the results in the reference set's order.
func (r *Run) Rescore(qs []refset.Question) ([]Result, error) {
	other := refset.Other{Names: r.Expected.Other.Names, Values: r.Expected.Other.Values}
	byID := map[string][]Record{}
	for _, rec := range r.Records {
		byID[rec.ID] = append(byID[rec.ID], rec)
	}
	var out []Result
	for _, q := range qs {
		recs := byID[q.ID]
		if len(recs) == 0 {
			continue
		}
		e, ok := r.Expected.Questions[q.ID]
		if !ok {
			return nil, fmt.Errorf("question %s: no frozen ground truth", q.ID)
		}
		q := cloneQuestion(q)
		expected, err := Apply(&q, e)
		if err != nil {
			return nil, err
		}
		for _, rec := range recs {
			s, c := refset.Assess(q, rec.Answer, expected, other)
			out = append(out, Result{Record: rec, Question: q, Expected: expected, Score: s, Citation: c, Same: sameScore(s, rec.Score)})
		}
	}
	return out, nil
}

// cloneQuestion copies the slices Apply writes to.
func cloneQuestion(q refset.Question) refset.Question {
	q.Queries = slices.Clone(q.Queries)
	if q.Or != nil {
		alt := *q.Or
		alt.Queries = slices.Clone(alt.Queries)
		q.Or = &alt
	}
	return q
}

func sameScore(a, b refset.Score) bool {
	norm := func(s refset.Score) refset.Score {
		for _, p := range []*[]string{&s.Invented, &s.Misdated, &s.CrossHouse, &s.Notes} {
			if len(*p) == 0 {
				*p = nil
			}
		}
		return s
	}
	return reflect.DeepEqual(norm(a), norm(b))
}

// Summary is a run's verdict.
type Summary struct {
	Answers, Total, Correct      int
	InterpOnly, InterpOnlyOK     int
	Invented, CrossHouse, Tokens int
	CostEUR                      float64
	P50, P95                     int
	Same                         int
	// Templates counts the answers the server wrote as its template after
	// rejecting the model's text (status rejected_figures), over every
	// selected answer, interpretation-only ones included. Informative only.
	Templates int
	// Native counts the answers whose own text the server accepted (status
	// answered), over Generated: those that reached the second stage
	// (answered or rejected_figures). Informative only.
	Native, Generated int
	// AlwaysTemplate lists, sorted, the questions answered by the template
	// in every selected repetition: a systematic failure of the second
	// stage, not chance. Informative only.
	AlwaysTemplate []string
	// Pass: at least MinCorrect of the answers correct (not checked when no
	// answer is scored for its results), and no invented figure and no data
	// of the other house in any answer. Never true for no answer.
	Pass bool
	// Citations counts the answers whose text ties values to locations, by
	// coverage class; it is reported apart from the gate.
	Citations CitationCoverage
}

// CitationCoverage counts the applicable answers by class; the classes add
// up to Applicable.
type CitationCoverage struct {
	Applicable, Complete, Partial, Contradicting int
}

// Summarize totals results; interpretation-only questions are counted apart.
func Summarize(rs []Result) Summary {
	var s Summary
	var lat []int
	reps, tmpl := map[string]int{}, map[string]int{}
	for _, r := range rs {
		s.Answers++
		ok := r.Score.Correct()
		if r.Question.InterpretationOnly() {
			s.InterpOnly++
			if ok {
				s.InterpOnlyOK++
			}
		} else {
			s.Total++
			if ok {
				s.Correct++
			}
		}
		s.Invented += len(r.Score.Invented)
		s.CrossHouse += len(r.Score.CrossHouse)
		s.Tokens += r.Record.Tokens
		s.CostEUR += r.Record.CostEUR
		lat = append(lat, r.Record.ServerMS)
		if r.Same {
			s.Same++
		}
		reps[r.Record.ID]++
		switch r.Record.Answer.Status {
		case chat.StatusRejectedFigures:
			s.Templates++
			s.Generated++
			tmpl[r.Record.ID]++
		case chat.StatusAnswered:
			s.Native++
			s.Generated++
		}
		switch r.Citation.Class() {
		case refset.CitationComplete:
			s.Citations.Complete++
		case refset.CitationPartial:
			s.Citations.Partial++
		case refset.CitationContradicting:
			s.Citations.Contradicting++
		}
		if r.Citation.Applicable {
			s.Citations.Applicable++
		}
	}
	for id, n := range tmpl {
		if n == reps[id] {
			s.AlwaysTemplate = append(s.AlwaysTemplate, id)
		}
	}
	sort.Strings(s.AlwaysTemplate)
	sort.Ints(lat)
	s.P50, s.P95 = quantile(lat, 0.5), quantile(lat, 0.95)
	share, scored := s.Share()
	s.Pass = s.Answers > 0 && (!scored || share >= MinCorrect) && s.Invented == 0 && s.CrossHouse == 0
	return s
}

// Share is the share of correct answers, interpretation-only left out; ok is
// false when no answer is scored for its results, and the share is then
// not available.
func (s Summary) Share() (share float64, ok bool) {
	if s.Total == 0 {
		return 0, false
	}
	return float64(s.Correct) / float64(s.Total), true
}

// ShareText is the share of correct answers as reports write it: "145/150
// (96.7 %)", or "N/A" with no answer scored for its results.
func (s Summary) ShareText() string {
	return ratioText(s.Correct, s.Total)
}

// TemplatesText is the share of template answers: "48/160 (30.0 %)", or
// "N/A" with no answer.
func (s Summary) TemplatesText() string { return ratioText(s.Templates, s.Answers) }

// NativeText is the share of the model's own text accepted, over the
// answers that reached the second stage: "97/145 (66.9 %)", or "N/A".
func (s Summary) NativeText() string { return ratioText(s.Native, s.Generated) }

func ratioText(n, d int) string {
	if d == 0 {
		return "N/A"
	}
	return fmt.Sprintf("%d/%d (%.1f %%)", n, d, float64(n)/float64(d)*100)
}

func quantile(sorted []int, q float64) int {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(q*float64(len(sorted)-1)+0.5)]
}

// Tags reads refset/tags.yaml: tag → question ids.
func Tags(p string) (map[string][]string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var m map[string][]string
	return m, yaml.Unmarshal(b, &m)
}

// Select keeps the questions whose id matches one of only's comma-separated
// patterns (path.Match syntax: "rain-*") and, with tag, that carry it. Empty
// only and tag keep every question. It fails on a pattern or tag that
// selects nothing, so a typo is not a silent empty run.
func Select(qs []refset.Question, only, tag string, tags map[string][]string) ([]refset.Question, error) {
	out := qs
	if only != "" {
		keep := map[string]bool{}
		for _, p := range strings.Split(only, ",") {
			p = strings.TrimSpace(p)
			n := 0
			for _, q := range qs {
				ok, err := path.Match(p, q.ID)
				if err != nil {
					return nil, fmt.Errorf("pattern %q: %w", p, err)
				}
				if ok {
					keep[q.ID] = true
					n++
				}
			}
			if n == 0 {
				return nil, fmt.Errorf("no question matches %q (see `chateval list`)", p)
			}
		}
		// The reference set's order.
		out = slices.DeleteFunc(slices.Clone(qs), func(q refset.Question) bool { return !keep[q.ID] })
	}
	if tag != "" {
		ids, ok := tags[tag]
		if !ok {
			names := make([]string, 0, len(tags))
			for k := range tags {
				names = append(names, k)
			}
			sort.Strings(names)
			return nil, fmt.Errorf("no tag %q; tags: %s", tag, strings.Join(names, ", "))
		}
		out = slices.DeleteFunc(slices.Clone(out), func(q refset.Question) bool { return !slices.Contains(ids, q.ID) })
	}
	return out, nil
}

// InferClock estimates a run's clock from its answers: the fixtures hold
// readings up to the hour before the clock's hour, so the newest data hour
// any answer shows (local time of house A) plus 1 h 30 min is within the
// hour the data were loaded.
func InferClock(recs []Record) (time.Time, error) {
	loc, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		return time.Time{}, err
	}
	var newest time.Time
	for _, r := range recs {
		for _, d := range r.Answer.Data {
			for _, v := range d.NewestData {
				if v == nil {
					continue
				}
				t, err := time.ParseInLocation("2006-01-02T15:04", *v, loc)
				if err == nil && t.After(newest) {
					newest = t
				}
			}
		}
	}
	if newest.IsZero() {
		return time.Time{}, fmt.Errorf("no answer shows its newest data: pass -clock")
	}
	return newest.Add(90 * time.Minute).UTC(), nil
}
