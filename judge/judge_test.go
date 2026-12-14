package judge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/idaika/iot-chat-eval/agent"
	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/refset"
	"github.com/idaika/iot-chat-eval/replay"
)

func loadRun(t *testing.T, name string) *replay.Run {
	t.Helper()
	r, err := replay.Load(filepath.Join("..", "runs", name))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func allCases(t *testing.T, name string) []Case {
	t.Helper()
	qs, err := refset.Questions()
	if err != nil {
		t.Fatal(err)
	}
	cs, err := Cases(loadRun(t, name), qs, DefaultCatalog())
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func find1(t *testing.T, cs []Case, key string) Case {
	t.Helper()
	for _, c := range cs {
		if c.Key() == key {
			return c
		}
	}
	t.Fatalf("no case %s", key)
	return Case{}
}

// What the judge's provider receives: the question and the interpretation,
// places aliased, and nothing else. Every request of both recorded runs is
// scanned, the answer's text included in what must not appear.
func TestRequestHoldsOnlyQuestionAndAliasedInterpretation(t *testing.T) {
	cat := DefaultCatalog()
	for _, run := range []string{"run-1-sensors-first", "run-2-relative-periods"} {
		r := loadRun(t, run)
		for _, c := range allCases(t, run) {
			req := Build(c.Input, cat)
			if f := Scan(req, cat, c.Text); len(f) > 0 {
				t.Errorf("%s %s: %v\n%s", run, c.Key(), f, req.User)
			}
			// No figure of the data: values of the answer's rows never reach it.
			for _, rec := range r.Records {
				if rec.ID != c.ID || rec.Run != c.Run {
					continue
				}
				for _, d := range rec.Answer.Data {
					for _, row := range d.Rows {
						for _, v := range row.Values {
							if v == nil || *v == math.Trunc(*v) {
								continue
							}
							f := strconv.FormatFloat(*v, 'f', 1, 64)
							for _, s := range []string{f, strings.Replace(f, ".", ",", 1)} {
								if regexp.MustCompile(`(^|[^\d])` + regexp.QuoteMeta(s) + `($|[^\d])`).MatchString(req.User) {
									t.Errorf("%s %s: a row's value %s is in the request", run, c.Key(), s)
								}
							}
						}
					}
				}
			}
		}
	}
	// The exact message of one answer: what is sent, in full.
	c := find1(t, allCases(t, "run-2-relative-periods"), "follow-up-es/1/recorded")
	got := Build(c.Input, cat).User
	if !strings.HasPrefix(got, "Asked on Monday, 2026-10-26 at 16:30, house time.\n") {
		t.Errorf("request starts %q", got[:50])
	}
	for _, s := range []string{
		"- yesterday: 2026-10-25 to 2026-10-26\n",
		"- last week (Monday to Sunday): 2026-10-19 to 2026-10-26\n",
		"Earlier questions in this conversation, oldest first:\n1. ¿Cuál fue la temperatura media del location 1 (indoor) ayer?",
		"Question (es): ¿Y en el location 3 (outdoor)?",
		"1. metrics temperature (avg); places location 3 (outdoor);",
		"period 2026-10-25 to 2026-10-26 (end excluded)",
	} {
		if !strings.Contains(got, s) {
			t.Errorf("request lacks %q:\n%s", s, got)
		}
	}
	if strings.Contains(Build(c.Input, cat).System, "Jardín") {
		t.Error("the system prompt names a place")
	}
	// The latest value is shown without the period and grain the chat keeps.
	c = find1(t, allCases(t, "run-2-relative-periods"), "latest-salon-es/1/recorded")
	if got := Build(c.Input, cat).User; !strings.Contains(got, "places location 1 (indoor); grouped by location; the latest value\n") || strings.Contains(got, "grain") {
		t.Errorf("latest:\n%s", got)
	}
}

func TestScanFindsWhatMustNotBeSent(t *testing.T) {
	cat := DefaultCatalog()
	for want, user := range map[string]string{
		"place name Salón":         "Question (es): ¿Qué tal el salon?",
		"house name Casa de campo": "Question: the Casa de campo",
		"e-mail address":           "write to ana@example.com",
		"coordinates":              "at 40.416775",
		"SQL":                      "SELECT avg(t) FROM readings",
		"key":                      "sk-abcdefghijklmnopqrstuvwxyz",
		`forbidden text "La temperatura media fue 18,2 …"`: "La temperatura media fue 18,2 °C ayer",
	} {
		f := Scan(Request{User: user}, cat, "La temperatura media fue 18,2 °C")
		if !slices.Contains(f, want) {
			t.Errorf("%q: findings %v, want %q", user, f, want)
		}
	}
	if f := Scan(Request{User: "Question (en): What about location 2 (indoor) from September 20?"}, cat); len(f) > 0 {
		t.Errorf("a clean request: %v", f)
	}
}

func TestAliasText(t *testing.T) {
	cat := DefaultCatalog()
	for in, want := range map[string]string{
		"que temperatura hay en el salon":        "que temperatura hay en el location 1 (indoor)",
		"¿Y en el Dormitorio dos? ¿y dos días?":  "¿Y en el location 2 (indoor)? ¿y dos días?",
		"JARDÍN y Salón de la Casa de Campo":     "location 3 (outdoor) y location 1 (indoor) de la the house",
		"¿Qué temperatura hace ahora en el Den?": "¿Qué temperatura hace ahora en el Den?",
		"salones": "salones",
	} {
		if got := AliasText(cat, in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := NamedPlaces(cat, "compara el jardin y el salón y el Jardín"); !slices.Equal(got, []string{"Jardín", "Salón"}) {
		t.Errorf("NamedPlaces: %v", got)
	}
}

// Altered interpretations are labelled by the scorer: moving yesterday back
// a day is a wrong reading, and so on.
func TestAlteredInterpretations(t *testing.T) {
	cs := allCases(t, "run-2-relative-periods")
	c := find1(t, cs, "avg-yesterday-es/1/alt-period")
	if c.Label || c.Input.Queries[0].Period.Start != "2026-10-24T00:00" {
		t.Errorf("alt-period: label %v, start %s", c.Label, c.Input.Queries[0].Period.Start)
	}
	c = find1(t, cs, "avg-month-en/1/alt-period")
	if c.Label || c.Input.Queries[0].Period.Start != "2026-08-01T00:00" || c.Input.Queries[0].Period.End != "2026-09-01T00:00" {
		t.Errorf("alt-period of a month: %+v", c.Input.Queries[0].Period)
	}
	c = find1(t, cs, "latest-salon-es/1/alt-place")
	if c.Label || len(c.Input.Queries[0].Locations) != 2 {
		t.Errorf("alt-place: label %v, %v", c.Label, c.Input.Queries[0].Locations)
	}
	c = find1(t, cs, "battery-es/1/alt-metric")
	if c.Label || c.Input.Queries[0].Metrics[0].Metric != "signal" {
		t.Errorf("alt-metric: label %v, %v", c.Label, c.Input.Queries[0].Metrics)
	}
	// No latest period to move, and the weather has no place.
	for _, k := range []string{"latest-salon-es/1/alt-period", "rain-last-month-es/1/alt-place", "action-en/1/alt-metric"} {
		for _, x := range cs {
			if x.Key() == k {
				t.Errorf("%s: should not exist", k)
			}
		}
	}
	var recorded, altered, altWrong int
	for _, c := range cs {
		if c.Variant == Recorded {
			recorded++
			continue
		}
		altered++
		if !c.Label {
			altWrong++
		}
	}
	if recorded != 160 || altered < 60 || altWrong < altered*3/4 {
		t.Errorf("recorded %d, altered %d of which wrong %d", recorded, altered, altWrong)
	}
	// The recorded answers are not touched by Alter.
	if a := find1(t, cs, "avg-yesterday-es/1/recorded"); a.Input.Queries[0].Period.Start != "2026-10-25T00:00" || !a.Label {
		t.Errorf("recorded changed: %+v", a.Input.Queries[0].Period)
	}
}

// A refusal question's label is its status: declining is the right reading.
func TestLabelOfRefusals(t *testing.T) {
	q := refset.Question{Status: []string{chat.StatusUnanswerable}}
	if Label(q, refset.Score{Status: false, Interpretation: true}) {
		t.Error("answering a refusal question is not a correct reading")
	}
	if !Label(refset.Question{Status: []string{chat.StatusAnswered}}, refset.Score{Status: false, Interpretation: true}) {
		t.Error("an answered question's label is its Interpretation")
	}
}

// fake is a judge's model: it answers what decide says, or fails.
type fake struct {
	decide func(user string) (bool, error)
	calls  int
	users  []string
}

func (f *fake) Complete(_ context.Context, msgs []agent.Message, tools []agent.ToolSpec) (agent.Message, agent.Usage, error) {
	f.calls++
	f.users = append(f.users, msgs[len(msgs)-1].Content)
	if len(tools) != 1 || tools[0].Name != "verdict" {
		return agent.Message{}, agent.Usage{}, errors.New("no verdict tool")
	}
	ok, err := f.decide(msgs[len(msgs)-1].Content)
	if err != nil {
		return agent.Message{}, agent.Usage{}, err
	}
	args := `{"matches":false,"reason":"another period"}`
	if ok {
		args = `{"matches":true,"reason":"matches"}`
	}
	return agent.Message{ToolCalls: []agent.ToolCall{{ID: "v", Name: "verdict", Arguments: args}}}, agent.Usage{}, nil
}

func TestAskNeverFails(t *testing.T) {
	j := &Judge{Model: &fake{decide: func(string) (bool, error) { return false, errors.New("503 overloaded") }}, Catalog: DefaultCatalog()}
	if v := j.Ask(context.Background(), Request{User: "x"}); v.Judged || !strings.Contains(v.Error, "503") {
		t.Errorf("provider error: %+v", v)
	}
	j.Model = &fake{decide: func(string) (bool, error) { return true, nil }}
	if v := j.Ask(context.Background(), Request{User: "x"}); !v.Judged || !v.Matches {
		t.Errorf("verdict: %+v", v)
	}
	slow := &fake{decide: func(string) (bool, error) { time.Sleep(50 * time.Millisecond); return true, nil }}
	j = &Judge{Model: ctxModel{slow}, Timeout: 5 * time.Millisecond}
	if v := j.Ask(context.Background(), Request{User: "x"}); v.Judged {
		t.Errorf("timeout: %+v", v)
	}
}

// ctxModel honours the context's deadline, as the real clients do.
type ctxModel struct{ m agent.Completer }

func (c ctxModel) Complete(ctx context.Context, msgs []agent.Message, tools []agent.ToolSpec) (agent.Message, agent.Usage, error) {
	type res struct {
		m   agent.Message
		err error
	}
	ch := make(chan res, 1)
	go func() { m, _, err := c.m.Complete(ctx, msgs, tools); ch <- res{m, err} }()
	select {
	case r := <-ch:
		return r.m, agent.Usage{}, r.err
	case <-ctx.Done():
		return agent.Message{}, agent.Usage{}, ctx.Err()
	}
}

func outcome(variant string, label, judged, matches bool) Outcome {
	return Outcome{Case: Case{Variant: variant, Label: label}, Verdict: Verdict{Judged: judged, Matches: matches},
		Input: fmt.Sprint(variant, label, judged, matches)}
}

// Agreement, both disagreement directions, not judged, and the threshold.
func TestCalibrate(t *testing.T) {
	var os []Outcome
	for range 14 {
		os = append(os, outcome(Recorded, true, true, true))
	}
	os = append(os, outcome(Recorded, false, true, true))  // judge accepts what the scorer fails
	os = append(os, outcome(AltPeriod, true, true, false)) // judge rejects what the scorer passes
	os = append(os, outcome(AltPeriod, false, false, false))
	for range 3 {
		os = append(os, outcome(AltMetric, false, true, false))
	}
	r := Calibrate(os, 0.85)
	if r.All != (Part{20, 17}) || r.Recorded != (Part{15, 14}) || r.Altered != (Part{5, 3}) {
		t.Errorf("parts %+v %+v %+v", r.All, r.Recorded, r.Altered)
	}
	// Repetitions with the same input count once: 5 distinct inputs, 2 agree.
	if r.Distinct != (Part{5, 2}) {
		t.Errorf("distinct %+v", r.Distinct)
	}
	if r.JudgeAcceptsScorerFails != 1 || r.JudgeRejectsScorerPasses != 1 || r.NotJudged != 1 || len(r.Disagreements) != 3 {
		t.Errorf("disagreements %+v", r)
	}
	// 5 readings the scorer fails: 3 rejected by the judge, 1 accepted, 1
	// not judged; 4 rejections, 1 of a reading the scorer passes.
	if r.Recall() != (Part{5, 3}) || r.Precision() != (Part{4, 3}) {
		t.Errorf("recall %+v, precision %+v", r.Recall(), r.Precision())
	}
	if !r.Pass() || r.Agreement() != 0.85 {
		t.Errorf("0.85 at 0.85: pass %v, %v", r.Pass(), r.Agreement())
	}
	if Calibrate(os, 0.9).Pass() {
		t.Error("0.85 passes 0.9")
	}
	if Calibrate(nil, 0.9).Pass() {
		t.Error("an empty calibration passes")
	}
}

func fingerprint(model string) Fingerprint {
	return NewFingerprint(agent.Config{Provider: "anthropic", Model: model})
}

// The judge is used on conversations only with a passed calibration of its
// fingerprint; another model or prompt is refused, the old one accepted
// again; a newer reference set warns.
func TestAuthorize(t *testing.T) {
	dir := t.TempDir()
	cat := DefaultCatalog()
	a, b := fingerprint("judge-large"), fingerprint("judge-other")
	if _, _, err := Authorize(dir, a, cat); !errors.Is(err, ErrNotCalibrated) && !strings.Contains(err.Error(), "no calibration") {
		t.Fatalf("no record: %v", err)
	}
	rec := Record(a, 0.9, []RunResult{NewRunResult("run-x", Result{Threshold: 0.9, All: Part{10, 10}}, false)}, cat, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC))
	if err := replay.WriteJSON(CalibrationPath(dir, a), rec); err != nil {
		t.Fatal(err)
	}
	if _, warn, err := Authorize(dir, a, cat); err != nil || len(warn) != 0 {
		t.Fatalf("calibrated: %v %v", warn, err)
	}
	_, _, err := Authorize(dir, b, cat)
	if err == nil || !strings.Contains(err.Error(), `model "judge-other", not "judge-large"`) {
		t.Fatalf("another model: %v", err)
	}
	p := a
	p.Prompt = strings.Repeat("0", 64)
	p.ID = p.id()
	if _, _, err := Authorize(dir, p, cat); err == nil || !strings.Contains(err.Error(), "another prompt") {
		t.Fatalf("another prompt: %v", err)
	}
	if _, _, err := Authorize(dir, a, cat); err != nil {
		t.Fatalf("restored: %v", err)
	}
	// A failed calibration is refused.
	failed := rec
	failed.Passed = false
	_ = replay.WriteJSON(CalibrationPath(dir, a), failed)
	if _, _, err := Authorize(dir, a, cat); err == nil {
		t.Fatal("a failed calibration is accepted")
	}
	// The reference set and the catalog changed after the calibration.
	rec.QuestionsSHA256, rec.CatalogSHA256 = "old", "old"
	_ = replay.WriteJSON(CalibrationPath(dir, a), rec)
	_, warn, err := Authorize(dir, a, cat)
	if err != nil || len(warn) != 2 || !strings.Contains(warn[0], "questions.yaml") || !strings.Contains(warn[1], "catalog") {
		t.Fatalf("newer reference set: %v %v", warn, err)
	}
}

// The fingerprint changes with the model, the endpoint, the sampling, and
// the prompt; its id is checked.
func TestFingerprint(t *testing.T) {
	a := fingerprint("m")
	if !a.Valid() || a.ID == fingerprint("n").ID {
		t.Error("model")
	}
	tmp := 0.0
	if a.ID == NewFingerprint(agent.Config{Provider: "anthropic", Model: "m", Temperature: &tmp}).ID {
		t.Error("temperature")
	}
	if a.ID == NewFingerprint(agent.Config{Provider: "anthropic", Model: "m", BaseURL: "http://localhost:1"}).ID {
		t.Error("host")
	}
	a.Model = "x"
	if a.Valid() {
		t.Error("a tampered fingerprint is valid")
	}
	b, err := os.ReadFile("prompt.md")
	if err != nil || string(b) != prompt {
		t.Error("the embedded prompt is prompt.md")
	}
}

// The calendar the judge gets: Monday-to-Sunday weeks, calendar months, the
// last 7 days with today, across the change to winter time.
func TestCalendar(t *testing.T) {
	loc := madrid
	c := CalendarAt(time.Date(2026, 10, 24, 12, 30, 0, 0, loc)) // a Saturday
	for name, got := range map[string]Span{"yesterday": c.Yesterday, "last week": c.LastWeek, "last month": c.LastMonth,
		"last 7 days": c.Last7Days, "before yesterday": c.BeforeYesterday, "this week": c.ThisWeek} {
		want := map[string]string{"yesterday": "2026-10-23 to 2026-10-24", "last week": "2026-10-12 to 2026-10-19",
			"last month": "2026-09-01 to 2026-10-01", "last 7 days": "2026-10-18 to 2026-10-25",
			"before yesterday": "2026-10-22 to 2026-10-23", "this week": "2026-10-19 to 2026-10-26"}[name]
		if got.String() != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	// On a Monday, last week ends yesterday; on the 1st, last month is the one before.
	c = CalendarAt(time.Date(2026, 11, 2, 9, 0, 0, 0, loc))
	if c.LastWeek.String() != "2026-10-26 to 2026-11-02" || c.Yesterday.String() != "2026-11-01 to 2026-11-02" {
		t.Errorf("Monday: %s, %s", c.LastWeek, c.Yesterday)
	}
	if c = CalendarAt(time.Date(2026, 1, 1, 9, 0, 0, 0, loc)); c.LastMonth.String() != "2025-12-01 to 2026-01-01" {
		t.Errorf("January 1: %s", c.LastMonth)
	}
	if c.LastDays(3).String() != "2025-12-30 to 2026-01-02" {
		t.Errorf("last 3 days: %s", c.LastDays(3))
	}
}

// How many disagreements the threshold allows, and a calibration that passes
// only when every run passed; a run stopped early never passes.
func TestCalibrationRecord(t *testing.T) {
	for _, c := range []struct {
		n    int
		th   float64
		want int
	}{{235, 0.9, 23}, {160, 0.9, 16}, {10, 0.85, 1}, {10, 1, 0}, {3, 0.9, 0}} {
		if got := MaxDisagreements(c.n, c.th); got != c.want {
			t.Errorf("MaxDisagreements(%d, %v) = %d, want %d", c.n, c.th, got, c.want)
		}
	}
	cat := DefaultCatalog()
	day := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	pass := NewRunResult("run-1", Result{Threshold: 0.9, All: Part{10, 10}}, false)
	fail := NewRunResult("run-2", Result{Threshold: 0.9, All: Part{10, 5}}, false)
	early := NewRunResult("run-2", Result{Threshold: 0.9, All: Part{10, 10}}, true)
	if !pass.Pass || fail.Pass || early.Pass {
		t.Errorf("run results: %v %v %v", pass.Pass, fail.Pass, early.Pass)
	}
	fp := fingerprint("m")
	if c := Record(fp, 0.9, []RunResult{pass, fail}, cat, day); c.Passed {
		t.Error("a failed run passes the calibration")
	}
	if c := Record(fp, 0.9, nil, cat, day); c.Passed {
		t.Error("a calibration on no run passes")
	}
	c := Record(fp, 0.9, []RunResult{pass}, cat, day).WithRun(fail, cat, day)
	if c.Passed || c.RunNames() != "run-1, run-2" {
		t.Errorf("with a failed run: %v %s", c.Passed, c.RunNames())
	}
	again := NewRunResult("run-2", Result{Threshold: 0.9, All: Part{10, 9}}, false)
	if c = c.WithRun(again, cat, day); !c.Passed || len(c.Runs) != 2 {
		t.Errorf("run-2 again: %+v", c)
	}
	if r, ok := c.RunResult("run-2"); !ok || r.Agree != 9 {
		t.Errorf("run-2: %+v", r)
	}
}

// The rendered input is pinned to InputFormat: a change of what the judge is
// shown must raise the version, so that it needs a new calibration.
func TestInputFormat(t *testing.T) {
	pinned := map[string]string{"1": "4842ed8798cb620d4eae498aa8b885a365e25aa02b3abfb24328ab124aee3419"}
	h := sha256.New()
	for _, run := range []string{"run-1-sensors-first", "run-2-relative-periods"} {
		for _, c := range allCases(t, run) {
			h.Write([]byte(Build(c.Input, DefaultCatalog()).User))
		}
	}
	got := hex.EncodeToString(h.Sum(nil))
	if pinned[InputFormat] != got {
		t.Errorf("the judge's input changed (sha256 %s): raise judge.InputFormat and pin the new hash here", got)
	}
}
