package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/idaika/iot-chat-eval/agent"
	"github.com/idaika/iot-chat-eval/judge"
	"github.com/idaika/iot-chat-eval/refset"
	"github.com/idaika/iot-chat-eval/replay"
)

// newCompleter makes the judge's model client; tests replace it with a fake.
var newCompleter = agent.New

// today is the date of a calibration record; tests fix it.
var today = time.Now

const calibrationsDir = "judge/calibrations"

func yesNo(b bool) string { return map[bool]string{true: "match", false: "MISMATCH"}[b] }

func reasonOf(v judge.Verdict) string {
	if !v.Judged {
		return "(" + v.Error + ")"
	}
	return v.Reason
}

// judgeSetup reads JUDGE_*; it fails on a setup that is set but wrong.
func judgeSetup() (judge.Setup, bool, error) {
	s, configured, err := judge.SetupFromEnv()
	if configured && err != nil {
		return s, true, fmt.Errorf("the judge's model (see docs/judge.md):\n%w", err)
	}
	return s, configured, nil
}

// calibrationSet is a run with its calibration cases.
type calibrationSet struct {
	run   *replay.Run
	cases []judge.Case
}

func loadSet(s *sel, name string, qs []refset.Question, cat judge.Catalog) (calibrationSet, error) {
	r, err := s.run(name)
	if err != nil {
		return calibrationSet{}, err
	}
	cases, err := judge.Cases(r, qs, cat)
	return calibrationSet{r, cases}, err
}

// limits bound a live judge: stopAt is the most disagreements before it is
// stopped (-1: never), and budget the requests left (nil: no cap).
type limits struct {
	timeout time.Duration
	stopAt  int
	budget  *int
}

// Why a live judge stopped before the end.
const (
	stopDisagreements = "disagreements"
	stopBudget        = "budget"
	stopErrors        = "errors"
)

// maxErrorsInARow stops a live judge whose provider fails every request: a
// model that does not exist, a wrong key, an exhausted quota. Its answers
// are not judged, which says nothing about the model.
const maxErrorsInARow = 3

// judgeLive asks the model for the cases of a run without a usable verdict
// of this judge, once per distinct input, and records the verdicts in the
// run's judge.json: a verdict recorded earlier is kept, and an input that was
// not judged is asked again on the next run, not twice in one. A request the
// scan blocks is never sent. It stops once the judge has more disagreements
// than lim.stopAt, or when the budget is spent.
func judgeLive(ctx context.Context, cfg agent.Config, set calibrationSet, cat judge.Catalog, lim limits, out io.Writer) (*judge.RunVerdicts, string, error) {
	model, err := newCompleter(cfg)
	if err != nil {
		return nil, "", err
	}
	fp := judge.NewFingerprint(cfg)
	rv, err := judge.LoadVerdicts(set.run.Dir)
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return nil, "", err
	case rv != nil && rv.Fingerprint.ID != fp.ID:
		fmt.Fprintf(out, "runs/%s/%s held the verdicts of judge %s: they are replaced\n", set.run.Meta.Name, judge.VerdictsFile, rv.Fingerprint.ID)
		rv = nil
	}
	if rv == nil {
		rv = &judge.RunVerdicts{Fingerprint: fp}
	}
	j := &judge.Judge{Model: model, Catalog: cat, Timeout: lim.timeout}
	byInput := map[string]judge.Verdict{}
	items := map[string]judge.Item{}
	for _, it := range rv.Items {
		items[it.Key()] = it
		if it.Verdict.Judged {
			byInput[it.Input] = it.Verdict
		}
	}
	stopped, disagreements, errorsInARow := "", 0, 0
	for _, c := range set.cases {
		req := judge.Build(c.Input, cat)
		h := req.SHA256()
		v, ok := byInput[h]
		if !ok {
			if f := judge.Scan(req, cat, c.Text); len(f) > 0 {
				rv.Blocked++
				v = judge.Verdict{Error: judge.ErrBlocked(f).Error()}
			} else {
				if lim.budget != nil && *lim.budget <= 0 {
					stopped = stopBudget
					break
				}
				if lim.budget != nil {
					*lim.budget--
				}
				rv.Requests++
				v = j.Ask(ctx, req)
				if errorsInARow++; v.Judged {
					errorsInARow = 0
				}
			}
			byInput[h] = v
		}
		items[c.Key()] = judge.Item{ID: c.ID, Run: c.Run, Variant: c.Variant, Input: h, Verdict: v}
		if !(judge.Outcome{Case: c, Verdict: v}).Agree() {
			disagreements++
		}
		if errorsInARow >= maxErrorsInARow {
			stopped = stopErrors
			break
		}
		if lim.stopAt >= 0 && disagreements > lim.stopAt {
			stopped = stopDisagreements
			break
		}
	}
	// The cases' order, then items of questions not selected.
	rv.Items = rv.Items[:0]
	seen := map[string]bool{}
	for _, c := range set.cases {
		if it, ok := items[c.Key()]; ok {
			rv.Items = append(rv.Items, it)
			seen[c.Key()] = true
		}
	}
	var rest []judge.Item
	for k, it := range items {
		if !seen[k] {
			rest = append(rest, it)
		}
	}
	sort.Slice(rest, func(i, j int) bool { return rest[i].Key() < rest[j].Key() })
	rv.Items = append(rv.Items, rest...)
	return rv, stopped, replay.WriteJSON(filepath.Join(set.run.Dir, judge.VerdictsFile), rv)
}

// outcomes are the recorded verdicts of every case; a case without one is
// not judged.
func outcomes(rv *judge.RunVerdicts, cases []judge.Case, cat judge.Catalog) []judge.Outcome {
	var out []judge.Outcome
	for _, c := range cases {
		v, _ := rv.Lookup(c, cat)
		out = append(out, judge.Outcome{Case: c, Verdict: v, Input: judge.Build(c.Input, cat).SHA256()})
	}
	return out
}

// judgeCmd judges the interpretations of a recorded run: live with the
// judge's model (JUDGE_MODEL), or replaying runs/<run>/judge.json without one.
func judgeCmd(args []string, out io.Writer) error {
	var s sel
	flags := flag.NewFlagSet("judge", flag.ContinueOnError)
	s.register(flags, true)
	name := flags.String("run", "", "run name (default: the newest)")
	timeout := flags.Duration("timeout", 90*time.Second, "time limit of one judge call")
	maxRequests := flags.Int("max-requests", 0, "stop after this many requests to the judge's provider (0: no cap)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	qs, _, err := s.questions()
	if err != nil {
		return err
	}
	cat := judge.DefaultCatalog()
	set, err := loadSet(&s, *name, qs, cat)
	if err != nil {
		return err
	}
	setup, live, err := judgeSetup()
	if err != nil {
		return err
	}
	if live && setup.Automatic() {
		return errors.New("JUDGE_MODELS chooses the judge automatically: use `chateval calibrate -escalate`, or set JUDGE_MODEL to judge with one model")
	}
	var rv *judge.RunVerdicts
	r := set.run
	if live {
		lim := limits{timeout: *timeout, stopAt: -1}
		if *maxRequests > 0 {
			lim.budget = maxRequests
		}
		fmt.Fprintf(out, "run %s — judge %s, live\n\n", r.Meta.Name, judge.NewFingerprint(setup.Base))
		var stopped string
		if rv, stopped, err = judgeLive(context.Background(), setup.Base, set, cat, lim, out); err != nil {
			return err
		}
		switch stopped {
		case stopBudget:
			fmt.Fprintf(out, "stopped at -max-requests %d: run it again to judge the rest\n", *maxRequests)
		case stopErrors:
			fmt.Fprintf(out, "stopped: the provider failed %d requests in a row: %s\n", maxErrorsInARow, lastError(rv))
		}
	} else {
		if rv, err = judge.LoadVerdicts(r.Dir); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("runs/%s has no %s: set JUDGE_PROVIDER and JUDGE_MODEL to judge it live (see docs/judge.md)", r.Meta.Name, judge.VerdictsFile)
		} else if err != nil {
			return err
		}
		fmt.Fprintf(out, "run %s — judge %s, recorded verdicts\n\n", r.Meta.Name, rv.Fingerprint)
	}
	judged := 0
	results := outcomes(rv, set.cases, cat)
	for _, o := range results {
		if o.Verdict.Judged {
			judged++
		}
		fmt.Fprintf(out, "%-26s run %d %-11s scorer %-8s judge %-10s %s\n", o.Case.ID, o.Case.Run, o.Case.Variant,
			yesNo(o.Case.Label), o.Verdict, reasonOf(o.Verdict))
	}
	fmt.Fprintf(out, "\njudged %d of %d interpretations, not judged %d", judged, len(results), len(results)-judged)
	if live {
		fmt.Fprintf(out, "; requests %d, blocked by the request scan %d", rv.Requests, rv.Blocked)
	}
	fmt.Fprintf(out, "\nthe judge is advisory: scores and the gate are replay's. Next: chateval calibrate -run %s\n", r.Meta.Name)
	return nil
}

// printResult prints a calibration's result on a run.
func printResult(out io.Writer, res judge.Result, disagreements bool) {
	if disagreements {
		for _, o := range res.Disagreements {
			fmt.Fprintf(out, "%-26s run %d %-11s scorer %-8s judge %-10s %s\n", o.Case.ID, o.Case.Run, o.Case.Variant, yesNo(o.Case.Label), o.Verdict, reasonOf(o.Verdict))
			if o.Case.Why != "" {
				fmt.Fprintf(out, "    scorer: %s\n", o.Case.Why)
			}
		}
		if len(res.Disagreements) > 0 {
			fmt.Fprintln(out)
		}
	}
	fmt.Fprintf(out, "agreement %d/%d (%.1f %%): recorded answers %d/%d (%.1f %%), altered %d/%d (%.1f %%)\n",
		res.All.Agree, res.All.Items, res.Agreement()*100, res.Recorded.Agree, res.Recorded.Items, res.Recorded.Share()*100,
		res.Altered.Agree, res.Altered.Items, res.Altered.Share()*100)
	fmt.Fprintf(out, "distinct interpretations (repetitions counted once): %d/%d (%.1f %%)\n", res.Distinct.Agree, res.Distinct.Items, res.Distinct.Share()*100)
	fmt.Fprintf(out, "disagreements: judge accepts what the scorer fails %d, judge rejects what the scorer passes %d, not judged %d\n",
		res.JudgeAcceptsScorerFails, res.JudgeRejectsScorerPasses, res.NotJudged)
	rc, pr := res.Recall(), res.Precision()
	fmt.Fprintf(out, "misreadings the scorer fails: the judge rejects %d/%d (recall %s); of its rejections, %d/%d are failed by the scorer (precision %s)\n",
		rc.Agree, rc.Items, pctText(rc), pr.Agree, pr.Items, pctText(pr))
	fmt.Fprintf(out, "threshold %.0f %% on the agreement over every answer: %s\n", res.Threshold*100, passText(res.Pass()))
}

func pctText(p judge.Part) string {
	if p.Items == 0 {
		return "N/A"
	}
	return fmt.Sprintf("%.1f %%", p.Share()*100)
}

func sameRunResult(a, b judge.RunResult) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// calibrateCmd compares the recorded verdicts of a run with the scorer's and
// records the calibration, passed or failed. With -escalate it examines the
// models of JUDGE_MODELS live, cheapest first, until one passes.
func calibrateCmd(args []string, out io.Writer) error {
	var s sel
	flags := flag.NewFlagSet("calibrate", flag.ContinueOnError)
	s.register(flags, false)
	name := flags.String("run", "", "run name (default: the newest)")
	threshold := flags.Float64("threshold", 0.9, "agreement the judge must reach, from 0 to 1")
	check := flags.Bool("check", false, "compare with the committed calibration record instead of writing it")
	dir := flags.String("calibrations", calibrationsDir, "directory of the calibration records")
	escalate := flags.Bool("escalate", false, "examine the models of JUDGE_MODELS live, cheapest first, until one passes -run and -confirm")
	confirm := flags.String("confirm", "", "with -escalate: a second run the passing model must also pass")
	maxRequests := flags.Int("max-requests", 500, "with -escalate: requests to the provider never exceeded, over every model")
	timeout := flags.Duration("timeout", 90*time.Second, "with -escalate: time limit of one judge call")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *threshold <= 0 || *threshold > 1 {
		return errors.New("-threshold: a share from 0 to 1, such as 0.9")
	}
	qs, _, err := s.questions()
	if err != nil {
		return err
	}
	cat := judge.DefaultCatalog()
	set, err := loadSet(&s, *name, qs, cat)
	if err != nil {
		return err
	}
	if *escalate {
		if *check || *confirm == "" || *confirm == set.run.Meta.Name || *maxRequests < 1 {
			return errors.New("-escalate needs -confirm with another run, a positive -max-requests, and no -check")
		}
		second, err := loadSet(&s, *confirm, qs, cat)
		if err != nil {
			return err
		}
		return escalateCmd(out, []calibrationSet{set, second}, cat, *threshold, *dir, *maxRequests, *timeout)
	}
	r := set.run
	rv, err := judge.LoadVerdicts(r.Dir)
	if err != nil {
		return fmt.Errorf("%w (run `chateval judge -run %s` with the judge's model first)", err, r.Meta.Name)
	}
	rec, err := judge.LoadCalibration(*dir, rv.Fingerprint)
	hasRecord := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if *check && hasRecord {
		*threshold = rec.Threshold
	}
	res := judge.Calibrate(outcomes(rv, set.cases, cat), *threshold)
	fmt.Fprintf(out, "calibration of judge %s\non run %s: the judge's verdict against the scorer's reading verdict (Interpretation; Status where the chat must decline)\n\n", rv.Fingerprint, r.Meta.Name)
	printResult(out, res, true)
	path := judge.CalibrationPath(*dir, rv.Fingerprint)
	if *check {
		// Every recorded judge.json is part of its judge's calibration record.
		var entry judge.RunResult
		ok := false
		if hasRecord {
			entry, ok = rec.RunResult(r.Meta.Name)
		}
		switch {
		case !ok:
			fmt.Fprintf(out, "%s holds no calibration of judge %s on run %s: run chateval calibrate -run %s\n", *dir, rv.Fingerprint.ID, r.Meta.Name, r.Meta.Name)
			return errFail
		case entry.StoppedEarly && res.Pass():
			fmt.Fprintf(out, "%s says the judge was stopped early, but its verdicts pass\n", path)
			return errFail
		case entry.StoppedEarly:
			fmt.Fprintf(out, "%s holds this calibration (stopped early: failed)\n", path)
		case !sameRunResult(entry, judge.NewRunResult(r.Meta.Name, res, false)):
			fmt.Fprintf(out, "%s differs from this calibration\n", path)
			return errFail
		default:
			fmt.Fprintf(out, "%s holds this calibration\n", path)
		}
		return nil
	}
	run := judge.NewRunResult(r.Meta.Name, res, false)
	next := judge.Record(rv.Fingerprint, *threshold, []judge.RunResult{run}, cat, today())
	if hasRecord && rec.Threshold == *threshold {
		next = rec.WithRun(run, cat, today())
	}
	if hasRecord && rec.SameResult(next) {
		fmt.Fprintf(out, "recorded already in %s (%s)\n", path, rec.Date)
	} else if err := writeCalibration(*dir, next); err != nil {
		return err
	} else {
		fmt.Fprintf(out, "recorded in %s: commit it\n", path)
	}
	if !next.Passed {
		fmt.Fprintln(out, "the judge did not pass: it cannot be used on conversations")
		return errFail
	}
	fmt.Fprintf(out, "judge %s passed on %s and may be used on conversations\n", rv.Fingerprint.ID, next.RunNames())
	return nil
}

func writeCalibration(dir string, c judge.Calibration) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return replay.WriteJSON(judge.CalibrationPath(dir, c.Fingerprint), c)
}

// escalateCmd examines the models of JUDGE_MODELS in order, cheapest first:
// a model already calibrated is used or skipped without a call; any other is
// judged live on each run and stopped as soon as it can no longer pass. The
// first model that passes every run is the judge. The budget of requests is
// never exceeded; a model stopped by it is not recorded.
func escalateCmd(out io.Writer, sets []calibrationSet, cat judge.Catalog, threshold float64, dir string, maxRequests int, timeout time.Duration) error {
	setup, configured, err := judgeSetup()
	if err != nil {
		return err
	}
	if !configured || !setup.Automatic() {
		return errors.New("-escalate needs JUDGE_MODELS: the models to try, cheapest first, comma separated (see docs/judge.md)")
	}
	budget := maxRequests
	ctx := context.Background()
	var names []string
	for _, set := range sets {
		names = append(names, set.run.Meta.Name)
	}
	fmt.Fprintf(out, "escalation over %s, threshold %.0f %% on %s, at most %d requests\n", strings.Join(setup.Models, ", "), threshold*100, strings.Join(names, " and "), maxRequests)
	for _, cfg := range setup.Configs() {
		fp := judge.NewFingerprint(cfg)
		fmt.Fprintf(out, "\n%s\n", fp)
		if rec, err := judge.LoadCalibration(dir, fp); err == nil {
			if rec.Passed {
				fmt.Fprintf(out, "  passed already on %s (%s): it is the judge\n", rec.RunNames(), rec.Date)
				return nil
			}
			fmt.Fprintf(out, "  failed already on %s (%s): skipped\n", rec.RunNames(), rec.Date)
			continue
		}
		var runs []judge.RunResult
		passed, unavailable := true, false
		for _, set := range sets {
			lim := limits{timeout: timeout, stopAt: judge.MaxDisagreements(len(set.cases), threshold), budget: &budget}
			before := budget
			rv, stopped, err := judgeLive(ctx, cfg, set, cat, lim, io.Discard)
			if err != nil {
				return err
			}
			res := judge.Calibrate(outcomes(rv, set.cases, cat), threshold)
			if err := keepVerdicts(set.run, rv); err != nil {
				return err
			}
			if stopped == stopErrors {
				fmt.Fprintf(out, "  %s: unavailable, the provider failed %d requests in a row; not recorded:\n    %s\n", set.run.Meta.Name, maxErrorsInARow, lastError(rv))
				unavailable = true
				break
			}
			if stopped == stopBudget {
				fmt.Fprintf(out, "  %s: the budget of %d requests is spent; not recorded. Run again with a larger -max-requests to go on.\n", set.run.Meta.Name, maxRequests)
				return errFail
			}
			run := judge.NewRunResult(set.run.Meta.Name, res, stopped == stopDisagreements)
			runs = append(runs, run)
			how := fmt.Sprintf("agreement %.1f %%", run.Agreement*100)
			if run.StoppedEarly {
				how = fmt.Sprintf("stopped: more than the %d disagreements the threshold allows", lim.stopAt)
			}
			fmt.Fprintf(out, "  %s: %d requests, %s: %s\n", set.run.Meta.Name, before-budget, how, passText(run.Pass))
			if !run.Pass {
				passed = false
				break
			}
		}
		if unavailable {
			continue
		}
		rec := judge.Record(fp, threshold, runs, cat, today())
		if err := writeCalibration(dir, rec); err != nil {
			return err
		}
		if passed {
			fmt.Fprintf(out, "\njudge %s passed: recorded in %s. Commit it with the runs' judge.json; %d requests in all.\n", fp.ID, judge.CalibrationPath(dir, fp), maxRequests-budget)
			return nil
		}
		fmt.Fprintf(out, "  recorded as failed in %s\n", judge.CalibrationPath(dir, fp))
	}
	fmt.Fprintf(out, "\nno model of JUDGE_MODELS passed; %d requests in all\n", maxRequests-budget)
	return errFail
}

// lastError is the error of the last verdict that was not judged.
func lastError(rv *judge.RunVerdicts) string {
	for i := len(rv.Items) - 1; i >= 0; i-- {
		if e := rv.Items[i].Verdict.Error; e != "" {
			return strings.Join(strings.Fields(e), " ")
		}
	}
	return ""
}

// keepVerdicts keeps a copy of a model's verdicts examined by an escalation,
// runs/<run>/judge.<fingerprint id>.json: judge.json holds only the last
// model's, and the others are needed to review why a model failed. The
// copies are not committed.
func keepVerdicts(r *replay.Run, rv *judge.RunVerdicts) error {
	return replay.WriteJSON(filepath.Join(r.Dir, "judge."+rv.Fingerprint.ID+".json"), rv)
}
