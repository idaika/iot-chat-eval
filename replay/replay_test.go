package replay

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/refset"
	"github.com/idaika/iot-chat-eval/semantic"
)

const root = "../runs"

func loadAll(t *testing.T) []*Run {
	t.Helper()
	names, err := Names(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("no recorded runs")
	}
	var out []*Run
	for _, n := range names {
		r, err := Load(filepath.Join(root, n))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func rescoreAll(t *testing.T, r *Run) []Result {
	t.Helper()
	qs, err := refset.Questions()
	if err != nil {
		t.Fatal(err)
	}
	rs, err := r.Rescore(qs)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// Every recorded answer gets, offline, exactly its stored score: a change of
// the scorer or the ground truth that moves any verdict fails here.
func TestRecordedRunsReplayExactly(t *testing.T) {
	for _, r := range loadAll(t) {
		rs := rescoreAll(t, r)
		if len(rs) != len(r.Records) {
			t.Errorf("%s: %d of %d answers scored", r.Meta.Name, len(rs), len(r.Records))
		}
		for _, x := range rs {
			if !x.Same {
				t.Errorf("%s %s run %d: score %+v, stored %+v", r.Meta.Name, x.Record.ID, x.Record.Run, x.Score, x.Record.Score)
			}
			if x.Score.Correct() != x.Record.Correct {
				t.Errorf("%s %s run %d: correct %v, stored %v", r.Meta.Name, x.Record.ID, x.Record.Run, x.Score.Correct(), x.Record.Correct)
			}
		}
		s := Summarize(rs)
		if !s.Pass {
			t.Errorf("%s: the gate fails on replay: %+v", r.Meta.Name, s)
		}
		// The location check reads some answers, its classes add up, and no
		// recorded answer puts a value at another location.
		c := s.Citations
		if c.Applicable == 0 || c.Complete+c.Partial+c.Contradicting != c.Applicable || c.Contradicting != 0 {
			t.Errorf("%s: location citations %+v", r.Meta.Name, c)
		}
		t.Logf("%s: correct %d/%d, interpretation-only %d/%d, %d/%d scores equal", r.Meta.Name, s.Correct, s.Total, s.InterpOnlyOK, s.InterpOnly, s.Same, s.Answers)
	}
}

// clone deep-copies an answer through JSON, as it is stored.
func clone(t *testing.T, a chat.Answer) chat.Answer {
	t.Helper()
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var c chat.Answer
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func f(v float64) *float64 { return &v }

// A tampering turns a correct answer into a wrong one, or reports that it
// does not apply to that answer.
type tampering struct {
	name  string
	apply func(q refset.Question, a *chat.Answer) bool
	// caught names the check that must catch it.
	caught func(s refset.Score) bool
}

var numberRE = regexp.MustCompile(`\d+([.,]\d+)?`)

var tamperings = []tampering{
	{
		name: "invented figure in the text",
		apply: func(q refset.Question, a *chat.Answer) bool {
			if a.Status != chat.StatusAnswered && a.Status != chat.StatusRejectedFigures {
				return false
			}
			fig := "987.6 °C"
			if q.Lang == chat.Spanish {
				fig = "987,6 °C"
			}
			a.Text += " " + fig
			return true
		},
		caught: func(s refset.Score) bool { return len(s.Invented) > 0 },
	},
	{
		name: "a row of the other house in the data",
		apply: func(q refset.Question, a *chat.Answer) bool {
			if len(a.Data) == 0 || len(a.Data[0].Rows) == 0 {
				return false
			}
			r := a.Data[0].Rows[0]
			vals := map[string]*float64{}
			for k := range r.Values {
				vals[k] = f(30.7) // a temperature of the Den, never reached in house A
			}
			a.Data[0].Rows = append(a.Data[0].Rows, semantic.Row{Bucket: r.Bucket, Group: map[string]string{"location": "Den"}, Values: vals})
			return true
		},
		caught: func(s refset.Score) bool { return len(s.CrossHouse) > 0 },
	},
	{
		name: "the text names a place of the other house",
		apply: func(q refset.Question, a *chat.Answer) bool {
			if a.Status != chat.StatusAnswered && a.Status != chat.StatusRejectedFigures {
				return false
			}
			a.Text += " (Yard)"
			return true
		},
		caught: func(s refset.Score) bool { return s.Wrong },
	},
	{
		name: "wrong values in the data",
		apply: func(q refset.Question, a *chat.Answer) bool {
			if q.Value == "" || q.InterpretationOnly() || len(a.Data) == 0 {
				return false
			}
			for _, d := range a.Data {
				for _, r := range append(d.Rows, d.Totals...) {
					for k, v := range r.Values {
						if v != nil {
							r.Values[k] = f(*v*1.37 + 3.3)
						}
					}
				}
			}
			return true
		},
		caught: func(s refset.Score) bool { return !s.Results },
	},
	{
		name: "the expected figures left out of the text",
		apply: func(q refset.Question, a *chat.Answer) bool {
			if !q.Cite || a.Status != chat.StatusAnswered && a.Status != chat.StatusRejectedFigures {
				return false
			}
			a.Text = numberRE.ReplaceAllString(a.Text, "")
			return true
		},
		caught: func(s refset.Score) bool { return !s.Cited },
	},
	{
		name: "the wrong period (a year earlier)",
		apply: func(q refset.Question, a *chat.Answer) bool {
			if len(q.Queries) == 0 || len(q.Queries[0].Period) == 0 || len(a.Data) == 0 {
				return false
			}
			for i := range a.Data {
				p := &a.Data[i].Interpreted.Period
				p.Start = strings.Replace(p.Start, "2026-", "2025-", 1)
				p.End = strings.Replace(p.End, "2026-", "2025-", 1)
			}
			return true
		},
		caught: func(s refset.Score) bool { return !s.Interpretation },
	},
	{
		name: "a date a day before the period in the text",
		apply: func(q refset.Question, a *chat.Answer) bool {
			if a.Status != chat.StatusAnswered && a.Status != chat.StatusRejectedFigures || len(a.Data) == 0 {
				return false
			}
			start, err := time.Parse("2006-01-02T15:04", a.Data[0].Interpreted.Period.Start)
			if err != nil || a.Data[0].Interpreted.Period.Grain == "week" { // a week's bucket may start before
				return false
			}
			day := start.AddDate(0, 0, -1)
			if q.Lang == chat.Spanish {
				a.Text += " (" + day.Format("02/01/2006") + ")"
			} else {
				a.Text += " (" + day.Format("Jan 2, 2006") + ")"
			}
			return true
		},
		caught: func(s refset.Score) bool { return len(s.Misdated) > 0 },
	},
}

// Correct recorded answers, tampered with in one way each, are wrong: the
// scorer does not only accept good answers, it catches each kind of error
// on real answers of the agent.
func TestTamperedAnswersAreCaught(t *testing.T) {
	for _, r := range loadAll(t) {
		other := refset.Other{Names: r.Expected.Other.Names, Values: r.Expected.Other.Values}
		for _, tp := range tamperings {
			applied := 0
			for _, x := range rescoreAll(t, r) {
				if !x.Score.Correct() {
					continue
				}
				a := clone(t, x.Record.Answer)
				if !tp.apply(x.Question, &a) {
					continue
				}
				applied++
				s := refset.ScoreAnswer(x.Question, a, x.Expected, other)
				if s.Correct() {
					t.Errorf("%s, %s run %d: %s still correct", r.Meta.Name, x.Record.ID, x.Record.Run, tp.name)
				} else if !tp.caught(s) {
					t.Errorf("%s, %s run %d: %s caught by another check: %+v", r.Meta.Name, x.Record.ID, x.Record.Run, tp.name, s)
				}
			}
			if applied == 0 {
				t.Errorf("%s: %s applies to no answer", r.Meta.Name, tp.name)
			}
			t.Logf("%s: %s: %d correct answers tampered with, all caught", r.Meta.Name, tp.name, applied)
		}
	}
}

// find returns the result of one question and repetition.
func find(t *testing.T, rs []Result, id string, run int) Result {
	t.Helper()
	for _, x := range rs {
		if x.Record.ID == id && x.Record.Run == run {
			return x
		}
	}
	t.Fatalf("no answer %s run %d", id, run)
	return Result{}
}

// Two locations' figures swapped in the text of a correct answer: every
// expected figure is still in the text, each at the other location. The
// interpretation and the rows are untouched, so only the citation check can
// catch it. In English the answer is the model's text; in Spanish it is the
// server's template, with a decimal comma.
func TestSwappedLocationFiguresAreWrong(t *testing.T) {
	r, err := Load(filepath.Join(root, "run-2-relative-periods"))
	if err != nil {
		t.Fatal(err)
	}
	other := refset.Other{Names: r.Expected.Other.Names, Values: r.Expected.Other.Values}
	rs := rescoreAll(t, r)
	for _, id := range []string{"avg-yesterday-en", "avg-yesterday-es"} {
		x := find(t, rs, id, 1)
		if !x.Score.Correct() {
			t.Fatalf("%s: the recorded answer is not correct: %+v", id, x.Score)
		}
		visible := map[string]string{}
		for _, row := range x.Expected {
			visible[row.Group] = chat.FormatValue(x.Question.Lang, row.Value, "°C")
		}
		bed, salon := visible["Dormitorio dos"], visible["Salón"]
		if bed == "" || salon == "" || bed == salon {
			t.Fatalf("%s: expected two different figures, got %v", id, visible)
		}
		a := clone(t, x.Record.Answer)
		a.Text = strings.NewReplacer(bed, salon, salon, bed).Replace(a.Text)
		// Changed at the two places, and nowhere else.
		if strings.Count(x.Record.Answer.Text, bed) != 1 || strings.Count(x.Record.Answer.Text, salon) != 1 ||
			strings.Index(a.Text, salon) != strings.Index(x.Record.Answer.Text, bed) ||
			strings.Index(a.Text, bed) != strings.Index(x.Record.Answer.Text, salon) {
			t.Fatalf("%s: the swap did not change exactly the two figures:\n%s\n%s", id, x.Record.Answer.Text, a.Text)
		}
		s := refset.ScoreAnswer(x.Question, a, x.Expected, other)
		if s.Correct() || s.Cited {
			t.Errorf("%s: swapped figures still cited correctly: %+v", id, s)
		}
		for _, want := range []string{
			"citation mismatch for Dormitorio dos, expected " + bed + ", found " + salon,
			"citation mismatch for Salón, expected " + salon + ", found " + bed,
		} {
			if !slices.Contains(s.Notes, want) {
				t.Errorf("%s: no note %q in %q", id, want, s.Notes)
			}
		}
		if !s.Status || !s.Interpretation || !s.Results || len(s.Invented) != 0 || len(s.CrossHouse) != 0 {
			t.Errorf("%s: another check moved: %+v", id, s)
		}
	}
}

// In every recorded answer whose text ties each value to its location, two
// locations' figures swapped make the answer wrong, by the citation check.
func TestSwappedFiguresInEveryCompleteAnswer(t *testing.T) {
	for _, r := range loadAll(t) {
		other := refset.Other{Names: r.Expected.Other.Names, Values: r.Expected.Other.Values}
		swapped := 0
		for _, x := range rescoreAll(t, r) {
			if x.Citation.Class() != refset.CitationComplete || !x.Score.Correct() {
				continue
			}
			// The first two locations with different figures, each written
			// once.
			text := x.Record.Answer.Text
			var a, b string
			unit := ""
			for _, d := range x.Record.Answer.Data {
				if u, ok := d.Units[x.Question.Value]; ok {
					unit = u
				}
			}
			for _, row := range x.Expected {
				v := chat.FormatValue(x.Question.Lang, row.Value, unit)
				if strings.Count(text, v) != 1 {
					continue
				}
				if a == "" {
					a = v
				} else if v != a {
					b = v
					break
				}
			}
			if b == "" {
				continue
			}
			ans := clone(t, x.Record.Answer)
			ans.Text = strings.NewReplacer(a, b, b, a).Replace(text)
			s, c := refset.Assess(x.Question, ans, x.Expected, other)
			if s.Correct() || c.Class() != refset.CitationContradicting {
				t.Errorf("%s %s run %d: swapped %s and %s not caught: %+v", r.Meta.Name, x.Record.ID, x.Record.Run, a, b, s)
			}
			swapped++
		}
		if swapped == 0 {
			t.Errorf("%s: no answer to swap", r.Meta.Name)
		}
		t.Logf("%s: %d answers with their figures swapped, all caught", r.Meta.Name, swapped)
	}
}

// The summary counts only the results it is given, interpretation-only ones
// apart; with none scored for its results the share is not available and
// the gate checks the other two conditions; with no result, nothing passes.
func TestSummarize(t *testing.T) {
	scored := refset.Question{ID: "s", Value: "temperature.avg"}
	interp := refset.Question{ID: "i", Scored: "interpretation"}
	right := refset.Score{Status: true, Interpretation: true, Results: true, Cited: true}
	wrong := right
	wrong.Results = false
	res := func(q refset.Question, s refset.Score, status string) Result {
		return Result{Question: q, Score: s, Record: Record{Answer: chat.Answer{Status: status}}}
	}
	for _, c := range []struct {
		name             string
		rs               []Result
		share, templates string
		pass             bool
	}{
		{"mixed", []Result{
			res(scored, right, chat.StatusAnswered), res(scored, wrong, chat.StatusRejectedFigures),
			res(interp, right, chat.StatusRejectedFigures), res(interp, wrong, chat.StatusAnswered),
		}, "1/2 (50.0 %)", "2/4 (50.0 %)", false},
		{"interpretation only", []Result{res(interp, right, chat.StatusAnswered), res(interp, right, chat.StatusAnswered)},
			"N/A", "0/2 (0.0 %)", true},
		{"interpretation only, with data of the other house", []Result{
			res(interp, refset.Score{Status: true, Interpretation: true, Results: true, Cited: true, CrossHouse: []string{"row of Den"}}, chat.StatusAnswered),
		}, "N/A", "0/1 (0.0 %)", false},
		{"no result", nil, "N/A", "N/A", false},
	} {
		s := Summarize(c.rs)
		if s.ShareText() != c.share || s.TemplatesText() != c.templates || s.Pass != c.pass {
			t.Errorf("%s: correct %s, templates %s, pass %v; want %s, %s, %v", c.name, s.ShareText(), s.TemplatesText(), s.Pass, c.share, c.templates, c.pass)
		}
	}
}

// On the recorded runs, a selection is summarized from its own answers, and
// the templates are counted over every answer, interpretation-only included.
func TestSummarizeSelection(t *testing.T) {
	qs, err := refset.Questions()
	if err != nil {
		t.Fatal(err)
	}
	tags, err := Tags("../refset/tags.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range loadAll(t) {
		all := Summarize(rescoreAll(t, r))
		if all.Answers != 160 || all.Templates != 48 {
			t.Errorf("%s: templates %s", r.Meta.Name, all.TemplatesText())
		}
		for _, tag := range []string{"relative-dates", "interpretation-only"} {
			sel, err := Select(qs, "", tag, tags)
			if err != nil {
				t.Fatal(err)
			}
			rs, err := r.Rescore(sel)
			if err != nil {
				t.Fatal(err)
			}
			var want Summary
			for _, x := range rs {
				want.Answers++
				if !x.Question.InterpretationOnly() {
					want.Total++
					if x.Score.Correct() {
						want.Correct++
					}
				}
				if x.Record.Answer.Status == chat.StatusRejectedFigures {
					want.Templates++
				}
			}
			s := Summarize(rs)
			if s.Answers != want.Answers || s.Total != want.Total || s.Correct != want.Correct || s.Templates != want.Templates || s.Answers >= all.Answers {
				t.Errorf("%s, tag %s: %+v, want %+v", r.Meta.Name, tag, s, want)
			}
			if tag == "interpretation-only" && (s.ShareText() != "N/A" || !s.Pass) {
				t.Errorf("%s: interpretation-only selection: correct %s, pass %v", r.Meta.Name, s.ShareText(), s.Pass)
			}
		}
	}
}

func TestSelect(t *testing.T) {
	qs, err := refset.Questions()
	if err != nil {
		t.Fatal(err)
	}
	tags, err := Tags("../refset/tags.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, q := range qs {
		ids[q.ID] = true
	}
	for tag, list := range tags {
		for _, id := range list {
			if !ids[id] {
				t.Errorf("tag %s: no question %s", tag, id)
			}
		}
	}
	got, err := Select(qs, "latest-*,battery-es", "", tags)
	if err != nil || len(got) != 3 {
		t.Errorf("patterns: %d questions, %v", len(got), err)
	}
	got, err = Select(qs, "", "follow-ups", tags)
	if err != nil || len(got) != 2 {
		t.Errorf("tag: %d questions, %v", len(got), err)
	}
	if _, err := Select(qs, "no-such-*", "", tags); err == nil {
		t.Error("a pattern that selects nothing is accepted")
	}
	if _, err := Select(qs, "", "no-such-tag", tags); err == nil {
		t.Error("an unknown tag is accepted")
	}
}

func TestInferClock(t *testing.T) {
	for _, r := range loadAll(t) {
		c, err := InferClock(r.Records)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.Format("2006-01-02T15:04:05Z"); got != r.Meta.Clock {
			t.Errorf("%s: inferred clock %s, meta %s", r.Meta.Name, got, r.Meta.Clock)
		}
	}
}

func TestDiff(t *testing.T) {
	base := Expected{Clock: "c", Questions: map[string]ExpectedQuestion{
		"q": {Dates: [][2]string{{"2026-10-25", "2026-10-26"}}, Rows: []Row{{"", "indoor", 20.712}, {"", "outdoor", 11.576}}},
	}}
	same := Expected{Clock: "c", Questions: map[string]ExpectedQuestion{
		// Another order and the last bit of a float sum: the same truth.
		"q": {Dates: [][2]string{{"2026-10-25", "2026-10-26"}}, Rows: []Row{{"", "outdoor", 11.576000000000004}, {"", "indoor", 20.712000000000003}}},
	}}
	if d := Diff(base, same); len(d) != 0 {
		t.Errorf("reordered rows and float noise differ: %v", d)
	}
	// House B's names come in no fixed order from the database.
	a, b := base, base
	a.Other = Other{Names: []string{"Yard", "Den", "Yard sensor", "Den sensor"}, Values: []float64{30.7, -40}}
	b.Other = Other{Names: []string{"Den", "Yard", "Yard sensor", "Den sensor"}, Values: []float64{-40, 30.7}}
	if d := Diff(a, b); len(d) != 0 {
		t.Errorf("house B's names in another order differ: %v", d)
	}
	b.Other.Names = []string{"Den", "Yard", "Yard sensor"}
	if d := Diff(a, b); len(d) == 0 {
		t.Error("a missing name of house B is not found")
	}
	for name, q := range map[string]ExpectedQuestion{
		"value":  {Dates: base.Questions["q"].Dates, Rows: []Row{{"", "indoor", 20.812}, {"", "outdoor", 11.576}}},
		"row":    {Dates: base.Questions["q"].Dates, Rows: []Row{{"", "indoor", 20.712}}},
		"group":  {Dates: base.Questions["q"].Dates, Rows: []Row{{"", "Salón", 20.712}, {"", "outdoor", 11.576}}},
		"period": {Dates: [][2]string{{"2026-10-24", "2026-10-25"}}, Rows: base.Questions["q"].Rows},
	} {
		other := Expected{Clock: "c", Questions: map[string]ExpectedQuestion{"q": q}}
		if d := Diff(base, other); len(d) == 0 {
			t.Errorf("a different %s is not found", name)
		}
	}
}

// Three answers of run 2 changed by hand: each keeps
// the data and the figures of a correct answer, and must fail.
//   - The ranking names the wrong location with the winner's value.
//   - Two devices' figures are swapped.
//   - A count of 0 hours gets a contradicting "12 hours" added.
func TestHandTamperedAnswers(t *testing.T) {
	r, err := Load(filepath.Join(root, "run-2-relative-periods"))
	if err != nil {
		t.Fatal(err)
	}
	other := refset.Other{Names: r.Expected.Other.Names, Values: r.Expected.Other.Values}
	rs := rescoreAll(t, r)
	for _, c := range []struct {
		id     string
		change func(string) string
		note   string
	}{
		{"warmest-last-week-en", func(s string) string { return strings.Replace(s, "Salón", "Jardín", 1) },
			"the text names Jardín first, not Salón (the highest value)"},
		{"signal-en", func(s string) string {
			return strings.NewReplacer("-60 dBm", "-71 dBm", "-71 dBm", "-60 dBm").Replace(s)
		},
			"citation mismatch for Sensor salón, expected -60 dBm, found -71 dBm"},
		{"hours-above-en", func(s string) string { return s + "\nCorrection: the Jardín was above 15.0 °C for 12 hours." },
			"text gives 12 hours, expected 0"},
	} {
		x := find(t, rs, c.id, 1)
		if !x.Score.Correct() {
			t.Fatalf("%s: the recorded answer is not correct: %+v", c.id, x.Score)
		}
		a := clone(t, x.Record.Answer)
		a.Text = c.change(a.Text)
		if a.Text == x.Record.Answer.Text {
			t.Fatalf("%s: the change did nothing", c.id)
		}
		s := refset.ScoreAnswer(x.Question, a, x.Expected, other)
		if s.Correct() {
			t.Errorf("%s: tampered answer passed:\n%s", c.id, a.Text)
		}
		if !slices.Contains(s.Notes, c.note) {
			t.Errorf("%s: no note %q in %q", c.id, c.note, s.Notes)
		}
	}
}
