package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/idaika/iot-chat-eval/agent"
	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/conversations"
	"github.com/idaika/iot-chat-eval/judge"
	"github.com/idaika/iot-chat-eval/refset"
	"github.com/idaika/iot-chat-eval/replay"
	"github.com/idaika/iot-chat-eval/semantic"
)

const testRun = "run-2-relative-periods"

// oracle is a fake judge's model: it answers each request's verdict from
// answer, or fails for the requests in fail.
type oracle struct {
	answer func(user string) bool
	fail   map[string]bool
	down   bool // every request fails, as for a model that does not exist
	users  []string
}

func (o *oracle) Complete(_ context.Context, msgs []agent.Message, _ []agent.ToolSpec) (agent.Message, agent.Usage, error) {
	user := msgs[len(msgs)-1].Content
	o.users = append(o.users, user)
	if o.down {
		return agent.Message{}, agent.Usage{}, errors.New("404 Not Found: the model has been deprecated")
	}
	if o.fail[user] {
		return agent.Message{}, agent.Usage{}, errors.New("529 overloaded")
	}
	args, _ := json.Marshal(map[string]any{"matches": o.answer(user), "reason": "fake"})
	return agent.Message{ToolCalls: []agent.ToolCall{{ID: "v", Name: "verdict", Arguments: string(args)}}}, agent.Usage{}, nil
}

// copyRun copies a recorded run, without its verdicts, into root.
func copyRun(t *testing.T, root, run string) {
	t.Helper()
	dir := filepath.Join(root, run)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"meta.json", "answers.json", "expected.json"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "runs", run, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// setup copies a recorded run into a temporary runs directory, configures
// the judge, and makes the fake its model.
func setup(t *testing.T, o *oracle) (root string) {
	t.Helper()
	root = t.TempDir()
	copyRun(t, root, testRun)
	t.Setenv("JUDGE_PROVIDER", "anthropic")
	t.Setenv("JUDGE_MODEL", "fake-judge")
	old := newCompleter
	newCompleter = func(agent.Config) (agent.Completer, error) { return o, nil }
	t.Cleanup(func() { newCompleter = old })
	oldToday := today
	today = func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { today = oldToday })
	return root
}

func runArgs(root string, extra ...string) []string {
	return append([]string{"-runs", root, "-tags", filepath.Join("..", "..", "refset", "tags.yaml"), "-run", testRun}, extra...)
}

// labels maps each request of the run's calibration set to the scorer's verdict.
func labels(t *testing.T, root string) map[string]bool { return runLabels(t, root, testRun) }

func runLabels(t *testing.T, root, run string) map[string]bool {
	t.Helper()
	r, err := replay.Load(filepath.Join(root, run))
	if err != nil {
		t.Fatal(err)
	}
	qs, _ := refset.Questions()
	cs, err := judge.Cases(r, qs, judge.DefaultCatalog())
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]bool{}
	for _, c := range cs {
		m[judge.Build(c.Input, judge.DefaultCatalog()).User] = c.Label
	}
	return m
}

var verdictLine = regexp.MustCompile(`(?m)^\S+\s+run \d+ \S+\s+scorer .*$`)

// A fake judge's verdicts are recorded, then replayed with no model: the
// same verdicts. A provider error leaves its answers "not judged" and does
// not fail the command; judging again asks only for those.
func TestJudgeRecordsAndReplays(t *testing.T) {
	o := &oracle{}
	root := setup(t, o)
	want := labels(t, root)
	o.answer = func(u string) bool { return want[u] }
	var failing string
	for u := range want {
		if strings.Contains(u, "location 2 (indoor)") && strings.Contains(u, "2026-09-01 to 2026-10-01") {
			failing = u
		}
	}
	if failing == "" {
		t.Fatal("no request for avg-month-en")
	}
	o.fail = map[string]bool{failing: true}
	var live bytes.Buffer
	if err := judgeCmd(runArgs(root), &live); err != nil {
		t.Fatal(err)
	}
	if len(o.users) != len(want) {
		t.Errorf("%d requests for %d distinct inputs", len(o.users), len(want))
	}
	if !regexp.MustCompile(`not judged [1-9]\d*;`).MatchString(live.String()) {
		t.Errorf("not judged:\n%s", live.String()[len(live.String())-300:])
	}
	for _, u := range o.users {
		if f := judge.Scan(judge.Request{User: u}, judge.DefaultCatalog()); len(f) > 0 {
			t.Errorf("a request held %v", f)
		}
	}
	t.Setenv("JUDGE_PROVIDER", "")
	t.Setenv("JUDGE_MODEL", "")
	var replayed bytes.Buffer
	if err := judgeCmd(runArgs(root), &replayed); err != nil {
		t.Fatal(err)
	}
	a, b := verdictLine.FindAllString(live.String(), -1), verdictLine.FindAllString(replayed.String(), -1)
	if len(a) == 0 || strings.Join(a, "\n") != strings.Join(b, "\n") {
		t.Errorf("replay differs from the live verdicts (%d vs %d lines)", len(a), len(b))
	}
	// Judging again asks only for what was not judged.
	t.Setenv("JUDGE_PROVIDER", "anthropic")
	t.Setenv("JUDGE_MODEL", "fake-judge")
	o.fail, o.users = nil, nil
	var again bytes.Buffer
	if err := judgeCmd(runArgs(root), &again); err != nil {
		t.Fatal(err)
	}
	if len(o.users) != 1 || !strings.Contains(again.String(), "not judged 0") {
		t.Errorf("%d requests the second time", len(o.users))
	}
}

// A judge that agrees with the scorer passes and is recorded; a judge that
// accepts everything fails on the altered interpretations and is not.
func TestCalibrateRecordsAndChecks(t *testing.T) {
	o := &oracle{}
	root := setup(t, o)
	want := labels(t, root)
	o.answer = func(u string) bool { return want[u] }
	cals := filepath.Join(root, "calibrations")
	if err := judgeCmd(runArgs(root), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := calibrateCmd(runArgs(root, "-calibrations", cals), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, s := range []string{"agreement 2", "(100.0 %)", "judge accepts what the scorer fails 0", "distinct interpretations (repetitions counted once): ", "threshold 90 % on the agreement over every answer: PASS", "recorded in"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("output lacks %q:\n%s", s, out.String())
		}
	}
	fp := judge.NewFingerprint(agent.Config{Provider: "anthropic", Model: "fake-judge"})
	rec, err := judge.LoadCalibration(cals, fp)
	if r, ok := rec.RunResult(testRun); err != nil || !rec.Passed || !ok || r.Agreement != 1 || rec.Date != "2026-12-14" {
		t.Fatalf("record %+v %v", rec, err)
	}
	if err := calibrateCmd(runArgs(root, "-calibrations", cals, "-check"), &bytes.Buffer{}); err != nil {
		t.Errorf("-check: %v", err)
	}
	// A passed calibration whose record is missing.
	b, _ := os.ReadFile(judge.CalibrationPath(cals, fp))
	_ = os.Remove(judge.CalibrationPath(cals, fp))
	if err := calibrateCmd(runArgs(root, "-calibrations", cals, "-check"), &bytes.Buffer{}); !errors.Is(err, errFail) {
		t.Errorf("-check without the record: %v", err)
	}
	_ = os.WriteFile(judge.CalibrationPath(cals, fp), b, 0o644)
	// Another verdict recorded: the committed calibration no longer holds.
	rv, _ := judge.LoadVerdicts(filepath.Join(root, testRun))
	rv.Items[0].Verdict.Matches = !rv.Items[0].Verdict.Matches
	_ = replay.WriteJSON(filepath.Join(root, testRun, judge.VerdictsFile), rv)
	if err := calibrateCmd(runArgs(root, "-calibrations", cals, "-check"), &bytes.Buffer{}); !errors.Is(err, errFail) {
		t.Errorf("-check after a change: %v", err)
	}

	// A judge that accepts everything.
	t.Setenv("JUDGE_MODEL", "yes-judge")
	o.answer = func(string) bool { return true }
	if err := judgeCmd(runArgs(root), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := calibrateCmd(runArgs(root, "-calibrations", cals), &out); !errors.Is(err, errFail) {
		t.Fatalf("an always-yes judge: %v\n%s", err, out.String())
	}
	if !regexp.MustCompile(`judge accepts what the scorer fails [1-9]\d*, judge rejects what the scorer passes 0`).MatchString(out.String()) ||
		!strings.Contains(out.String(), "FAIL") || !strings.Contains(out.String(), "cannot be used on conversations") {
		t.Errorf("output:\n%s", out.String())
	}
	// A failed calibration is recorded too, so that it is not paid for again.
	if rec, err := judge.LoadCalibration(cals, judge.NewFingerprint(agent.Config{Provider: "anthropic", Model: "yes-judge"})); err != nil || rec.Passed {
		t.Errorf("the failed calibration: %+v %v", rec, err)
	}
	// Its replay in CI matches its record.
	if err := calibrateCmd(runArgs(root, "-calibrations", cals, "-check"), &bytes.Buffer{}); err != nil {
		t.Errorf("-check of a failed calibration: %v", err)
	}
	// The threshold is a parameter.
	if err := calibrateCmd(runArgs(root, "-calibrations", cals, "-threshold", "0.5"), &bytes.Buffer{}); err != nil {
		t.Errorf("an always-yes judge at 50 %%: %v", err)
	}
}

func testLog(t *testing.T, dir string) string {
	t.Helper()
	q := func(metric, start, end string, locations ...string) chat.Interpretation {
		return chat.Interpretation{Metrics: []chat.MetricLabel{{Metric: metric, Aggregation: "avg"}}, Locations: locations,
			Period: semantic.Interpreted{Start: start + "T00:00", End: end + "T00:00", Grain: "day"}}
	}
	ex := func(id, question, text string, rating int, qs ...chat.Interpretation) conversations.Exchange {
		return conversations.Exchange{ID: id, Conversation: id, AskedAt: "2026-10-26T15:30:00Z", TimeZone: "Europe/Madrid",
			Lang: "es", Question: question, Status: chat.StatusAnswered, Interpreted: qs, Text: text, Rating: rating}
	}
	log := conversations.Log{Agent: "test", Exchanges: []conversations.Exchange{
		ex("good", "¿Qué temperatura media hizo ayer en el salon?", "La temperatura media del Salón fue de 21,0 °C el 25/10/2026.", 0,
			q("temperature", "2026-10-25", "2026-10-26", "Salón")),
		ex("wrong-day", "¿Qué temperatura media hizo ayer en el jardín?", "La temperatura media del Jardín fue de 12,0 °C el 24/10/2026.", -1,
			q("temperature", "2026-10-24", "2026-10-25", "Jardín")),
		ex("disliked", "Humedad del salón ayer", "La humedad media del Salón fue del 50 % el 25/10/2026.", -1,
			q("humidity", "2026-10-25", "2026-10-26", "Salón")),
	}}
	p := filepath.Join(dir, "log.json")
	if err := replay.WriteJSON(p, log); err != nil {
		t.Fatal(err)
	}
	return p
}

// The review page's button: refused without a passed calibration of the
// configured judge's fingerprint, accepted with it, refused for another
// model, accepted again when restored; a newer reference set only warns.
func TestConversationsJudgeNeedsCalibration(t *testing.T) {
	o := &oracle{answer: func(u string) bool { return !strings.Contains(u, "period 2026-10-24") }}
	root := setup(t, o)
	cals := filepath.Join(root, "calibrations")
	logPath := testLog(t, root)
	judged := filepath.Join(root, "judged.json")
	args := func(extra ...string) []string {
		return append([]string{"judge", "-log", logPath, "-judged", judged, "-calibrations", cals}, extra...)
	}
	err := conversationsCmd(args("-thumbs-down"), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "refused") || len(o.users) != 0 {
		t.Fatalf("no calibration: %v, %d calls", err, len(o.users))
	}
	fp := judge.NewFingerprint(agent.Config{Provider: "anthropic", Model: "fake-judge"})
	rec := judge.Record(fp, 0.9, []judge.RunResult{judge.NewRunResult(testRun, judge.Result{Threshold: 0.9, All: judge.Part{Items: 10, Agree: 10}}, false)}, judge.DefaultCatalog(), today())
	_ = os.MkdirAll(cals, 0o755)
	if err := replay.WriteJSON(judge.CalibrationPath(cals, fp), rec); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := conversationsCmd(args("-thumbs-down"), &out); err != nil {
		t.Fatalf("calibrated: %v", err)
	}
	if len(o.users) != 2 || strings.Contains(out.String(), "WARNING") {
		t.Errorf("👎 only: %d calls\n%s", len(o.users), out.String())
	}
	// Another model: refused.
	t.Setenv("JUDGE_MODEL", "fake-judge-2")
	if err := conversationsCmd(args("-only", "good"), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), `model "fake-judge-2"`) {
		t.Fatalf("another model: %v", err)
	}
	// Restored, and the reference set changed after the calibration: a warning.
	t.Setenv("JUDGE_MODEL", "fake-judge")
	rec.QuestionsSHA256 = "older"
	_ = replay.WriteJSON(judge.CalibrationPath(cals, fp), rec)
	out.Reset()
	if err := conversationsCmd(args("-unjudged"), &out); err != nil {
		t.Fatalf("restored: %v", err)
	}
	if !strings.Contains(out.String(), "WARNING: the reference set") || len(o.users) != 3 {
		t.Errorf("unjudged after 👎: %d calls\n%s", len(o.users), out.String())
	}
	// The review filter: the local check and the judge flag wrong-day only.
	out.Reset()
	if err := conversationsCmd([]string{"list", "-flagged", "-log", logPath, "-judged", judged, "-calibrations", cals}, &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "wrong-day") || strings.Contains(s, "good ") || strings.Contains(s, "disliked") ||
		!strings.Contains(s, `check period: "ayer" is 2026-10-25`) || !strings.Contains(s, "MISMATCH") || !strings.Contains(s, "3 exchanges, 1 flagged") {
		t.Errorf("list -flagged:\n%s", s)
	}
}

// Automatic choice of the judge: JUDGE_MODELS lists the models cheapest
// first; -escalate examines them in order, stops a model as soon as it can
// no longer pass, records failures, and confirms the first passing model on
// a second run. Conversations are then judged by the cheapest passing model,
// and a second escalation pays for nothing.
func TestEscalate(t *testing.T) {
	root := setup(t, &oracle{})
	const second = "run-1-sensors-first"
	copyRun(t, root, second)
	want := runLabels(t, root, testRun)
	for u, l := range runLabels(t, root, second) {
		want[u] = l
	}
	// cheap accepts everything; good agrees with the scorer; large is never reached.
	models := map[string]*oracle{
		"gone":  {down: true},
		"cheap": {answer: func(string) bool { return true }},
		"good":  {answer: func(u string) bool { return want[u] }},
		"large": {answer: func(u string) bool { return want[u] }},
	}
	newCompleter = func(c agent.Config) (agent.Completer, error) { return models[c.Model], nil }
	t.Setenv("JUDGE_MODEL", "")
	t.Setenv("JUDGE_MODELS", "gone,cheap, good,large")
	cals := filepath.Join(root, "calibrations")
	args := func(extra ...string) []string {
		return runArgs(root, append([]string{"-calibrations", cals, "-escalate", "-confirm", second}, extra...)...)
	}
	fpOf := func(m string) judge.Fingerprint {
		return judge.NewFingerprint(agent.Config{Provider: "anthropic", Model: m})
	}

	// By hand is the default: one model, and judge refuses a list.
	if err := judgeCmd(runArgs(root), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "-escalate") {
		t.Errorf("judge with JUDGE_MODELS: %v", err)
	}
	t.Setenv("JUDGE_MODEL", "good")
	if err := calibrateCmd(args(), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("JUDGE_MODEL and JUDGE_MODELS: %v", err)
	}
	t.Setenv("JUDGE_MODEL", "")
	if err := calibrateCmd(runArgs(root, "-calibrations", cals, "-escalate"), &bytes.Buffer{}); err == nil {
		t.Error("-escalate without -confirm")
	}

	// A budget too small: stopped, nothing recorded.
	var out bytes.Buffer
	if err := calibrateCmd(args("-max-requests", "6"), &out); !errors.Is(err, errFail) || !strings.Contains(out.String(), "budget of 6 requests is spent") {
		t.Fatalf("small budget: %v\n%s", err, out.String())
	}
	if _, err := judge.LoadCalibration(cals, fpOf("cheap")); err == nil {
		t.Error("a calibration stopped by the budget was recorded")
	}
	models["cheap"].users = nil

	// A model the provider rejects is unavailable: stopped after 3 errors in
	// a row, not recorded as failed, and the escalation goes on.
	gone := models["gone"]
	gone.users = nil
	out.Reset()
	if err := calibrateCmd(args(), &out); err != nil {
		t.Fatalf("escalation: %v\n%s", err, out.String())
	}
	distinct := 0
	for range runLabels(t, root, testRun) {
		distinct++
	}
	cheap, good := models["cheap"], models["good"]
	if n := len(cheap.users); n == 0 || n >= distinct {
		t.Errorf("cheap was not stopped early: %d requests of %d", n, distinct)
	}
	if len(good.users) != len(want) || len(models["large"].users) != 0 {
		t.Errorf("good %d requests for %d inputs, large %d", len(good.users), len(want), len(models["large"].users))
	}
	if len(gone.users) != 3 || !strings.Contains(out.String(), "unavailable, the provider failed 3 requests in a row") {
		t.Errorf("gone: %d requests\n%s", len(gone.users), out.String())
	}
	if _, err := judge.LoadCalibration(cals, fpOf("gone")); err == nil {
		t.Error("an unavailable model was recorded")
	}
	// Each examined model's verdicts are kept for review.
	for _, m := range []string{"gone", "cheap", "good"} {
		if _, err := os.Stat(filepath.Join(root, testRun, "judge."+fpOf(m).ID+".json")); err != nil {
			t.Errorf("verdicts of %s: %v", m, err)
		}
	}
	if rec, err := judge.LoadCalibration(cals, fpOf("cheap")); err != nil || rec.Passed || len(rec.Runs) != 1 || !rec.Runs[0].StoppedEarly {
		t.Errorf("cheap's record: %+v %v", rec, err)
	}
	if rec, err := judge.LoadCalibration(cals, fpOf("good")); err != nil || !rec.Passed || rec.RunNames() != testRun+", "+second {
		t.Errorf("good's record: %+v %v", rec, err)
	}
	for _, s := range []string{"stopped: more than the", "recorded as failed", "judge " + fpOf("good").ID + " passed"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("output lacks %q:\n%s", s, out.String())
		}
	}
	// CI replays both runs' verdicts of good against its record.
	t.Setenv("JUDGE_MODELS", "")
	t.Setenv("JUDGE_PROVIDER", "")
	for _, run := range []string{testRun, second} {
		a := append([]string{"-runs", root, "-tags", filepath.Join("..", "..", "refset", "tags.yaml"), "-run", run}, "-calibrations", cals, "-check")
		if err := calibrateCmd(a, &bytes.Buffer{}); err != nil {
			t.Errorf("-check %s: %v", run, err)
		}
	}

	// A second escalation pays for nothing.
	t.Setenv("JUDGE_PROVIDER", "anthropic")
	t.Setenv("JUDGE_MODELS", "cheap,good,large")
	cheap.users, good.users = nil, nil
	out.Reset()
	if err := calibrateCmd(args(), &out); err != nil || len(cheap.users)+len(good.users) != 0 ||
		!strings.Contains(out.String(), "failed already") || !strings.Contains(out.String(), "passed already") {
		t.Errorf("second escalation: %v, %d calls\n%s", err, len(cheap.users)+len(good.users), out.String())
	}

	// Conversations are judged by the cheapest model that passed.
	logPath := testLog(t, root)
	out.Reset()
	err := conversationsCmd([]string{"judge", "-log", logPath, "-judged", filepath.Join(root, "judged.json"), "-calibrations", cals, "-only", "good"}, &out)
	if err != nil || len(good.users) != 1 || !strings.Contains(out.String(), "judge "+fpOf("good").ID) {
		t.Errorf("conversations: %v, good %d calls\n%s", err, len(good.users), out.String())
	}
	// None passed: refused, with each model's reason.
	t.Setenv("JUDGE_MODELS", "cheap,large")
	if err := conversationsCmd([]string{"judge", "-log", logPath, "-judged", filepath.Join(root, "judged.json"), "-calibrations", cals, "-only", "good"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "calibrate -escalate") {
		t.Errorf("no passed model: %v", err)
	}
}

// Rating an exchange.
func TestRate(t *testing.T) {
	dir := t.TempDir()
	p := testLog(t, dir)
	if err := conversationsCmd([]string{"rate", "-log", p, "-id", "good", "-down"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	l, _ := conversations.LoadLog(p)
	if l.Find("good").Rating != conversations.ThumbsDown {
		t.Error("not rated")
	}
	if err := conversationsCmd([]string{"rate", "-log", p, "-id", "good"}, &bytes.Buffer{}); err == nil {
		t.Error("rate without a rating")
	}
}

// The synthetic questions are valid and none is a reference-set question.
func TestConversationQuestions(t *testing.T) {
	qs, err := conversations.LoadQuestions(filepath.Join("..", "..", conversations.QuestionsFile))
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := refset.Questions()
	for _, q := range qs {
		for _, r := range ref {
			if strings.EqualFold(q.Question, r.Question) {
				t.Errorf("%s is the reference set's %s", q.ID, r.ID)
			}
		}
	}
	if len(conversations.Conversations(qs)) < 10 {
		t.Errorf("%d conversations", len(conversations.Conversations(qs)))
	}
}
