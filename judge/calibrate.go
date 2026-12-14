package judge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/refset"
	"github.com/idaika/iot-chat-eval/replay"
)

// Variants of an answer in the calibration set: the recorded answer, and
// its interpretation altered on purpose in one way.
const (
	Recorded    = "recorded"
	AltPeriod   = "alt-period"
	AltMetric   = "alt-metric"
	AltPlace    = "alt-place"
	houseLayout = "2006-01-02T15:04"
)

// Alterations are the altered variants, in order.
var Alterations = []string{AltPeriod, AltMetric, AltPlace}

// Case is one item of the calibration set: an answer's interpretation, what
// the judge sees of it, and the scorer's verdict on it.
type Case struct {
	ID      string
	Run     int
	Variant string
	Input   Input
	// Label is the scorer's verdict on the reading: its Interpretation, or
	// its Status for a question the chat must decline (there the expected
	// interpretation is to query nothing, and Interpretation is always true).
	Label bool
	// Why is the scorer's notes on the reading, for the report.
	Why string
	// Text is the answer's text: never sent, scanned for.
	Text string
}

// Key identifies a case in a run.
func (c Case) Key() string { return fmt.Sprintf("%s/%d/%s", c.ID, c.Run, c.Variant) }

// Label is the scorer's verdict on an answer's reading of q.
func Label(q refset.Question, s refset.Score) bool {
	if !slices.Contains(q.Status, chat.StatusAnswered) {
		return s.Status
	}
	return s.Interpretation
}

// Cases is the calibration set of a run: every recorded answer to qs, and the
// first repetition of each question altered in each way that changes it.
// An altered answer is scored again: its label is the scorer's, never
// assumed wrong.
func Cases(r *replay.Run, qs []refset.Question, cat Catalog) ([]Case, error) {
	clock, err := time.Parse(time.RFC3339, r.Meta.Clock)
	if err != nil {
		return nil, fmt.Errorf("run %s: clock: %w", r.Meta.Name, err)
	}
	results, err := r.Rescore(qs)
	if err != nil {
		return nil, err
	}
	other := refset.Other{Names: r.Expected.Other.Names, Values: r.Expected.Other.Values}
	first := map[string]int{}
	for _, x := range results {
		if n, ok := first[x.Question.ID]; !ok || x.Record.Run < n {
			first[x.Question.ID] = x.Record.Run
		}
	}
	var out []Case
	for _, x := range results {
		a := x.Record.Answer
		c := newCase(x.Question, x.Record.Run, Recorded, a, x.Score, clock)
		if !c.Input.Judgeable() {
			continue
		}
		out = append(out, c)
		if x.Record.Run != first[x.Question.ID] {
			continue
		}
		for _, v := range Alterations {
			alt, ok := Alter(a, v, cat)
			if !ok || v == AltPlace && !checksPlaces(x.Question) {
				continue
			}
			s := refset.ScoreAnswer(x.Question, alt, x.Expected, other)
			out = append(out, newCase(x.Question, x.Record.Run, v, alt, s, clock))
		}
	}
	return out, nil
}

// checksPlaces reports whether the scorer reads the places of every reading
// of q: where it does not (the devices, a question with no place), a changed
// place is not a wrong reading for it, and no case is made.
func checksPlaces(q refset.Question) bool {
	reads := func(es []refset.ExpectedQuery) bool {
		return slices.ContainsFunc(es, func(e refset.ExpectedQuery) bool { return e.Locations != nil || e.Kinds != nil })
	}
	return reads(q.Queries) && (q.Or == nil || reads(q.Or.Queries))
}

// madrid is house A's time zone in fixtures.sql.
var madrid = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		panic(err)
	}
	return loc
}()

func newCase(q refset.Question, run int, variant string, a chat.Answer, s refset.Score, clock time.Time) Case {
	in := Input{AskedAt: clock.In(madrid), Lang: q.Lang, Before: q.Before, Question: q.Question, Status: a.Status}
	for _, d := range a.Data {
		in.Queries = append(in.Queries, d.Interpreted)
	}
	var why []string
	for _, n := range s.Notes {
		// The notes on the reading, not on the results or the text.
		if strings.HasPrefix(n, "query ") || strings.HasPrefix(n, "queried ") || strings.HasPrefix(n, "status ") {
			why = append(why, n)
		}
	}
	return Case{ID: q.ID, Run: run, Variant: variant, Input: in, Label: Label(q, s), Why: strings.Join(why, "; "), Text: a.Text}
}

// Alter returns a copy of a whose interpretation is changed in one way, and
// whether anything changed:
//   - alt-period moves every period back by its own length (a month for a
//     calendar month), so "yesterday" becomes the day before; the latest
//     value keeps its period;
//   - alt-metric swaps every metric for a neighbour (temperature and
//     humidity, battery and signal, the weather's for the sensors');
//   - alt-place queries other places in the first query that has places:
//     the named ones swapped for the rest, one kind for the other, or every
//     place for the first one.
//
// Weather-only queries keep their place. The rows are left as they were: the
// scorer reads the interpretation first.
func Alter(a chat.Answer, variant string, cat Catalog) (chat.Answer, bool) {
	out := a
	out.Data = make([]chat.DataBlock, len(a.Data))
	changed := false
	for i, d := range a.Data {
		in := cloneInterpretation(d.Interpreted)
		switch variant {
		case AltPeriod:
			changed = movePeriod(&in) || changed
		case AltMetric:
			changed = swapMetrics(&in) || changed
		case AltPlace:
			if !changed {
				changed = swapPlaces(&in, cat)
			}
		}
		d.Interpreted = in
		out.Data[i] = d
	}
	out.Interpreted = make([]chat.Interpretation, len(out.Data))
	for i, d := range out.Data {
		out.Interpreted[i] = d.Interpreted
	}
	return out, changed
}

func cloneInterpretation(in chat.Interpretation) chat.Interpretation {
	in.Metrics = slices.Clone(in.Metrics)
	in.Locations = slices.Clone(in.Locations)
	in.LocationKinds = slices.Clone(in.LocationKinds)
	in.GroupBy = slices.Clone(in.GroupBy)
	return in
}

func movePeriod(in *chat.Interpretation) bool {
	// The latest value's period, where there is one, is today: the scorer
	// does not read it.
	if slices.ContainsFunc(in.Metrics, func(m chat.MetricLabel) bool { return m.Aggregation == "latest" }) {
		return false
	}
	start, err1 := time.Parse(houseLayout, in.Period.Start)
	end, err2 := time.Parse(houseLayout, in.Period.End)
	if err1 != nil || err2 != nil || !end.After(start) {
		return false
	}
	if start.Day() == 1 && end.Equal(start.AddDate(0, 1, 0)) {
		start, end = start.AddDate(0, -1, 0), start
	} else {
		days := int(end.Sub(start).Hours()/24 + 0.5)
		start, end = start.AddDate(0, 0, -days), end.AddDate(0, 0, -days)
	}
	in.Period.Start, in.Period.End = start.Format(houseLayout), end.Format(houseLayout)
	in.PeriodText = ""
	return true
}

var metricSwap = map[string]string{"temperature": "humidity", "humidity": "temperature", "battery": "signal",
	"signal": "battery", "weather_temperature": "temperature", "precipitation": "weather_temperature"}

func swapMetrics(in *chat.Interpretation) bool {
	key := func(ms []chat.MetricLabel) []string {
		var ks []string
		for _, m := range ms {
			ks = append(ks, m.Metric+"."+m.Aggregation)
		}
		slices.Sort(ks)
		return ks
	}
	before := key(in.Metrics)
	changed := false
	for i, m := range in.Metrics {
		to, ok := metricSwap[m.Metric]
		if !ok {
			continue
		}
		in.Metrics[i] = chat.MetricLabel{Metric: to, Aggregation: m.Aggregation}
		if m.Metric == "precipitation" {
			in.Metrics[i].Aggregation = "avg"
		}
		changed = true
	}
	return changed && !slices.Equal(before, key(in.Metrics))
}

func swapPlaces(in *chat.Interpretation, cat Catalog) bool {
	weatherOnly := len(in.Metrics) > 0
	for _, m := range in.Metrics {
		if !cat.Weather(m.Metric) {
			weatherOnly = false
		}
	}
	if weatherOnly || len(cat.Places) < 2 {
		return false
	}
	kindsOf := func(names []string) []string {
		var ks []string
		for _, n := range names {
			if k := cat.Kind(n); k != "" && !slices.Contains(ks, k) {
				ks = append(ks, k)
			}
		}
		slices.Sort(ks)
		return ks
	}
	switch {
	case len(in.Locations) > 0:
		var rest []string
		for _, p := range cat.Places {
			if !slices.Contains(in.Locations, p.Name) {
				rest = append(rest, p.Name)
			}
		}
		if len(rest) == 0 {
			rest = []string{cat.Places[0].Name}
		}
		in.Locations = rest
		in.LocationKinds = kindsOf(rest)
	case len(in.LocationKinds) == 1 && len(cat.Kinds()) > 1:
		var ks []string
		for _, k := range cat.Kinds() {
			if k != in.LocationKinds[0] {
				ks = append(ks, k)
			}
		}
		in.LocationKinds = ks
	default:
		in.Locations = []string{cat.Places[0].Name}
		in.LocationKinds = kindsOf(in.Locations)
	}
	return true
}

// Item is one recorded verdict of a run's calibration set.
type Item struct {
	ID      string  `json:"id"`
	Run     int     `json:"run"`
	Variant string  `json:"variant"`
	Input   string  `json:"input_sha256"`
	Verdict Verdict `json:"verdict"`
}

// Key identifies the item's case.
func (it Item) Key() string { return fmt.Sprintf("%s/%d/%s", it.ID, it.Run, it.Variant) }

// RunVerdicts is runs/<run>/judge.json: the verdicts of one judge on a run's
// calibration set, replayed without a model.
type RunVerdicts struct {
	Fingerprint Fingerprint `json:"fingerprint"`
	// Requests sent to the provider and the requests Scan blocked.
	Requests int    `json:"requests"`
	Blocked  int    `json:"blocked"`
	Items    []Item `json:"items"`
}

// VerdictsFile is the name of the judge's verdicts in a run's directory.
const VerdictsFile = "judge.json"

// LoadVerdicts reads a run's judge.json; it is absent until a judge ran.
func LoadVerdicts(dir string) (*RunVerdicts, error) {
	b, err := os.ReadFile(filepath.Join(dir, VerdictsFile))
	if err != nil {
		return nil, err
	}
	var v RunVerdicts
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, VerdictsFile), err)
	}
	if !v.Fingerprint.Valid() {
		return nil, fmt.Errorf("%s: the fingerprint's id is not its hash", filepath.Join(dir, VerdictsFile))
	}
	return &v, nil
}

// Lookup returns the recorded verdict of c, if its input is the same; a
// changed input is "not judged".
func (v *RunVerdicts) Lookup(c Case, cat Catalog) (Verdict, bool) {
	for _, it := range v.Items {
		if it.Key() == c.Key() {
			if it.Input != Build(c.Input, cat).SHA256() {
				return Verdict{Error: "the input changed after it was judged"}, true
			}
			return it.Verdict, true
		}
	}
	return Verdict{Error: "no recorded verdict"}, false
}

// Part is the agreement on part of the calibration set.
type Part struct {
	Items int `json:"items"`
	Agree int `json:"agree"`
}

// Share is the part's agreement.
func (p Part) Share() float64 { return float64(p.Agree) / float64(max(p.Items, 1)) }

// Outcome is one case with the judge's verdict.
type Outcome struct {
	Case    Case
	Verdict Verdict
	// Input is the hash of the request: repetitions with the same
	// interpretation share it.
	Input string
}

// Agree: the judge was asked and says what the scorer says.
func (o Outcome) Agree() bool { return o.Verdict.Judged && o.Verdict.Matches == o.Case.Label }

// Result is a calibration: the judge's verdicts against the scorer's.
type Result struct {
	Threshold float64
	All       Part
	Recorded  Part
	Altered   Part
	// Distinct counts each distinct input once: the answers repeated with
	// the same interpretation weigh one.
	Distinct Part
	// The disagreements by direction; a case not judged counts as a
	// disagreement of its own kind.
	JudgeAcceptsScorerFails  int
	JudgeRejectsScorerPasses int
	NotJudged                int
	Disagreements            []Outcome
	// ScorerFails counts the cases whose reading the scorer fails, and
	// JudgeCatches those of them the judge rejects too: the judge's job on
	// conversations is to flag a misread question.
	ScorerFails, JudgeCatches int
}

// Recall is the share of the readings the scorer fails that the judge
// rejects too.
func (r Result) Recall() Part { return Part{Agree: r.JudgeCatches, Items: r.ScorerFails} }

// Precision is the share of the judge's rejections that the scorer fails too.
func (r Result) Precision() Part {
	return Part{Agree: r.JudgeCatches, Items: r.JudgeCatches + r.JudgeRejectsScorerPasses}
}

// Agreement is the share of cases where the judge says what the scorer says.
func (r Result) Agreement() float64 { return r.All.Share() }

// Pass: the agreement reaches the threshold.
func (r Result) Pass() bool { return r.All.Items > 0 && r.Agreement() >= r.Threshold }

// Calibrate compares the judge's verdicts with the scorer's labels. Only the
// verdicts are compared, not the reasons.
func Calibrate(outcomes []Outcome, threshold float64) Result {
	r := Result{Threshold: threshold}
	seen := map[string]bool{}
	for _, o := range outcomes {
		if !seen[o.Input] {
			seen[o.Input] = true
			r.Distinct.Items++
			if o.Agree() {
				r.Distinct.Agree++
			}
		}
		part := &r.Altered
		if o.Case.Variant == Recorded {
			part = &r.Recorded
		}
		r.All.Items++
		part.Items++
		if !o.Case.Label {
			r.ScorerFails++
			if o.Agree() {
				r.JudgeCatches++
			}
		}
		if o.Agree() {
			r.All.Agree++
			part.Agree++
			continue
		}
		switch {
		case !o.Verdict.Judged:
			r.NotJudged++
		case o.Verdict.Matches:
			r.JudgeAcceptsScorerFails++
		default:
			r.JudgeRejectsScorerPasses++
		}
		r.Disagreements = append(r.Disagreements, o)
	}
	return r
}

// MaxDisagreements is how many disagreements a judge can have on n cases
// and still reach the threshold: one more and it cannot pass.
func MaxDisagreements(n int, threshold float64) int {
	return n - int(math.Ceil(threshold*float64(n)-1e-9))
}

// RunResult is a calibration's result on one run.
type RunResult struct {
	Run                      string  `json:"run"`
	Agreement                float64 `json:"agreement"`
	Items                    int     `json:"items"`
	Agree                    int     `json:"agree"`
	Recorded                 Part    `json:"recorded"`
	Altered                  Part    `json:"altered"`
	Distinct                 Part    `json:"distinct_inputs"`
	JudgeAcceptsScorerFails  int     `json:"judge_accepts_scorer_fails"`
	JudgeRejectsScorerPasses int     `json:"judge_rejects_scorer_passes"`
	NotJudged                int     `json:"not_judged"`
	// StoppedEarly: the judge was stopped once it could no longer reach the
	// threshold; the cases after that were not asked, and count as not
	// judged.
	StoppedEarly bool `json:"stopped_early,omitempty"`
	Pass         bool `json:"pass"`
}

// NewRunResult is the record of a result on a run.
func NewRunResult(run string, r Result, stoppedEarly bool) RunResult {
	return RunResult{Run: run, Agreement: r.Agreement(), Items: r.All.Items, Agree: r.All.Agree,
		Recorded: r.Recorded, Altered: r.Altered, Distinct: r.Distinct,
		JudgeAcceptsScorerFails: r.JudgeAcceptsScorerFails, JudgeRejectsScorerPasses: r.JudgeRejectsScorerPasses,
		NotJudged: r.NotJudged, StoppedEarly: stoppedEarly, Pass: r.Pass() && !stoppedEarly}
}

// Calibration is the record of a judge's calibration, kept under
// judge/calibrations/<fingerprint id>.json and committed. It holds the
// result on each run it was examined on; it passed when every run passed.
// Only a judge with a passed calibration may be used on conversations; a
// failed one is kept too, so that escalation does not pay for it again.
type Calibration struct {
	Fingerprint     Fingerprint `json:"fingerprint"`
	Threshold       float64     `json:"threshold"`
	Passed          bool        `json:"passed"`
	Runs            []RunResult `json:"runs"`
	Date            string      `json:"date"`
	QuestionsSHA256 string      `json:"questions_sha256"`
	CatalogSHA256   string      `json:"catalog_sha256"`
}

// Record makes the calibration record of a judge's results on runs.
func Record(fp Fingerprint, threshold float64, runs []RunResult, cat Catalog, date time.Time) Calibration {
	passed := len(runs) > 0
	for _, r := range runs {
		passed = passed && r.Pass
	}
	return Calibration{Fingerprint: fp, Threshold: threshold, Passed: passed, Runs: runs,
		Date: date.UTC().Format("2006-01-02"), QuestionsSHA256: refset.QuestionsSHA256(), CatalogSHA256: cat.SHA256()}
}

// RunResult returns the result on a run, if the calibration holds one.
func (c Calibration) RunResult(run string) (RunResult, bool) {
	for _, r := range c.Runs {
		if r.Run == run {
			return r, true
		}
	}
	return RunResult{}, false
}

// WithRun returns the calibration with the result on r.Run replaced or added.
func (c Calibration) WithRun(r RunResult, cat Catalog, date time.Time) Calibration {
	runs := slices.DeleteFunc(slices.Clone(c.Runs), func(x RunResult) bool { return x.Run == r.Run })
	return Record(c.Fingerprint, c.Threshold, append(runs, r), cat, date)
}

// SameResult reports whether two records hold the same calibration, the date
// aside.
func (c Calibration) SameResult(d Calibration) bool {
	c.Date, d.Date = "", ""
	a, _ := json.Marshal(c)
	b, _ := json.Marshal(d)
	return string(a) == string(b)
}

// RunNames names the runs of the calibration.
func (c Calibration) RunNames() string {
	var ns []string
	for _, r := range c.Runs {
		ns = append(ns, r.Run)
	}
	return strings.Join(ns, ", ")
}

// CalibrationPath is where the record of a judge's calibration is kept.
func CalibrationPath(dir string, fp Fingerprint) string { return filepath.Join(dir, fp.ID+".json") }

// LoadCalibration reads the record of fp's calibration; fs.ErrNotExist when
// there is none.
func LoadCalibration(dir string, fp Fingerprint) (Calibration, error) {
	var c Calibration
	b, err := os.ReadFile(CalibrationPath(dir, fp))
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", CalibrationPath(dir, fp), err)
	}
	return c, nil
}

// Calibrations lists every calibration record in dir.
func Calibrations(dir string) ([]Calibration, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	var out []Calibration
	for _, p := range paths {
		var c Calibration
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &c); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out = append(out, c)
	}
	return out, nil
}

// ErrNotCalibrated is the refusal to use a judge without a passed
// calibration of its fingerprint.
var ErrNotCalibrated = errors.New("the judge has no passed calibration")

// Authorize allows the judge with fingerprint fp on conversations only when a
// passed calibration with that fingerprint is recorded in dir. It refuses
// with the reason otherwise: no calibration, a failed one, or how fp differs
// from the calibrated judges. A reference set or catalog that changed after
// the calibration only warns.
func Authorize(dir string, fp Fingerprint, cat Catalog) (Calibration, []string, error) {
	c, err := LoadCalibration(dir, fp)
	if errors.Is(err, fs.ErrNotExist) {
		why := fmt.Sprintf("%v: no calibration of %s in %s", ErrNotCalibrated, fp, dir)
		all, _ := Calibrations(dir)
		for _, o := range all {
			if o.Passed {
				why += fmt.Sprintf("\n  calibrated: judge %s differs in %s", o.Fingerprint.ID, strings.Join(o.Fingerprint.Differences(fp), ", "))
			}
		}
		return c, nil, errors.New(why + "\n  run `chateval judge` and `chateval calibrate` with this judge first")
	}
	if err != nil {
		return c, nil, err
	}
	if !c.Passed || c.Fingerprint.ID != fp.ID || !c.Fingerprint.Valid() {
		return c, nil, fmt.Errorf("%w: the calibration of %s did not pass", ErrNotCalibrated, fp)
	}
	var warn []string
	if c.QuestionsSHA256 != refset.QuestionsSHA256() {
		warn = append(warn, fmt.Sprintf("the reference set (refset/questions.yaml) changed after this judge's calibration of %s", c.Date))
	}
	if c.CatalogSHA256 != cat.SHA256() {
		warn = append(warn, fmt.Sprintf("the catalog (places and metrics) changed after this judge's calibration of %s", c.Date))
	}
	return c, warn, nil
}
