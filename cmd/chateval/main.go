// Command chateval scores recorded runs of IoT_B's chat against the
// reference set, offline, and computes the reference set's ground truth.
//
//	chateval list    [-only ids] [-tag t]           the questions and their tags
//	chateval replay  [-run name] [-only] [-tag] [-v] score a run again; exit 3 when the gate fails
//	chateval show    -id q [-run name] [-n k] [-v]   one question: expected vs. each answer
//	chateval compare -a name -b name [-only] [-tag]  question by question, two runs
//	chateval import  -from answers.json -name n ...  add a recorded run
//	chateval freeze  -run name [-check]              ground truth in PostgreSQL (DATABASE_URL)
//	chateval judge   [-run name] [-only] [-tag]      the interpretation judge on a run (JUDGE_*, or recorded)
//	chateval calibrate [-run name] [-threshold 0.9]  the judge against the scorer; records a passed calibration
//	chateval conversations record|rate|judge|list    the simulated real conversations
//
// Exit codes: 0 ok, 1 error, 2 usage, 3 the gate not met or a check differs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/groundtruth"
	"github.com/idaika/iot-chat-eval/refset"
	"github.com/idaika/iot-chat-eval/replay"
)

const usage = `usage: chateval <command> [flags]

commands:
  list     the questions of the reference set, with their tags
  replay   score a recorded run again (default: the newest run)
  show     one question: expected interpretation and rows, and each answer
  compare  two runs question by question
  import   add a recorded run of the agent
  freeze   compute a run's ground truth in PostgreSQL (DATABASE_URL)
  ask      ask the reference agent live: a free question, or reference-set questions
  run      ask the reference agent every selected question -n times and record the run
  judge    the interpretation judge on a run's answers and altered interpretations (live with JUDGE_*, else recorded)
  calibrate  the judge's verdicts against the scorer's; records the calibration (-escalate: JUDGE_MODELS, cheapest first)
  conversations  simulated real conversations: record, rate, judge, list

Selecting questions (list, replay, compare): -only "id1,rain-*" (patterns),
-tag weather (blocks in refset/tags.yaml).
Run "chateval <command> -h" for a command's flags.
`

// errFail is a check that ran and failed (exit 3).
var errFail = errors.New("check failed")

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmds := map[string]func([]string, io.Writer) error{
		"list": list, "replay": replayCmd, "show": show, "compare": compare, "import": importCmd, "freeze": freeze,
		"ask": ask, "run": runCmd, "judge": judgeCmd, "calibrate": calibrateCmd, "conversations": conversationsCmd,
	}
	cmd, ok := cmds[os.Args[1]]
	if !ok {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	err := cmd(os.Args[2:], os.Stdout)
	switch {
	case err == nil:
	case errors.Is(err, flag.ErrHelp):
		os.Exit(2)
	case errors.Is(err, errFail):
		os.Exit(3)
	default:
		fmt.Fprintln(os.Stderr, "chateval:", err)
		os.Exit(1)
	}
}

// common flags
type sel struct {
	root, tags, only, tag string
}

func (s *sel) register(fs *flag.FlagSet, filter bool) {
	fs.StringVar(&s.root, "runs", "runs", "directory of the recorded runs")
	fs.StringVar(&s.tags, "tags", filepath.Join("refset", "tags.yaml"), "tags file")
	if filter {
		fs.StringVar(&s.only, "only", "", `question ids or patterns, comma separated ("rain-*")`)
		fs.StringVar(&s.tag, "tag", "", "a block of questions (see list)")
	}
}

func (s *sel) questions() ([]refset.Question, map[string][]string, error) {
	qs, err := refset.Questions()
	if err != nil {
		return nil, nil, err
	}
	tags, err := replay.Tags(s.tags)
	if err != nil {
		return nil, nil, err
	}
	qs, err = replay.Select(qs, s.only, s.tag, tags)
	return qs, tags, err
}

func (s *sel) run(name string) (*replay.Run, error) {
	if name == "" {
		names, err := replay.Names(s.root)
		if err != nil {
			return nil, err
		}
		if len(names) == 0 {
			return nil, fmt.Errorf("no runs in %s", s.root)
		}
		name = names[len(names)-1]
	}
	return replay.Load(filepath.Join(s.root, name))
}

func list(args []string, out io.Writer) error {
	var s sel
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	s.register(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}
	qs, tags, err := s.questions()
	if err != nil {
		return err
	}
	of := map[string][]string{}
	for t, ids := range tags {
		for _, id := range ids {
			of[id] = append(of[id], t)
		}
	}
	for _, q := range qs {
		sort.Strings(of[q.ID])
		extra := ""
		if len(q.Before) > 0 {
			extra = fmt.Sprintf("  (after: %s)", strings.Join(q.Before, " / "))
		}
		fmt.Fprintf(out, "%-26s %s  %s%s\n%-29s[%s]\n", q.ID, q.Lang, q.Question, extra, "", strings.Join(of[q.ID], ", "))
	}
	names, _ := replay.Names(s.root)
	fmt.Fprintf(out, "\n%d questions. Runs: %s\n", len(qs), strings.Join(names, ", "))
	return nil
}

func replayCmd(args []string, out io.Writer) error {
	var s sel
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	s.register(fs, true)
	name := fs.String("run", "", "run name (default: the newest)")
	verbose := fs.Bool("v", false, "the notes of every wrong answer")
	store := fs.Bool("store", false, "store these scores as the run's own (after import and freeze)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	qs, _, err := s.questions()
	if err != nil {
		return err
	}
	r, err := s.run(*name)
	if err != nil {
		return err
	}
	rs, err := r.Rescore(qs)
	if err != nil {
		return err
	}
	if *store {
		if err := r.Store(rs); err != nil {
			return err
		}
		for i := range rs {
			rs[i].Same = true
		}
	}
	m := r.Meta
	fmt.Fprintf(out, "run %s — %s\nagent: %s %s; data clock %s\n\n", m.Name, m.Label, m.Provider, m.Model, m.Clock)
	for _, group := range byQuestion(rs) {
		q := group[0].Question
		var ok, interp, res int
		statuses := map[string]int{}
		var notes []string
		for _, x := range group {
			statuses[x.Record.Answer.Status]++
			if x.Score.Interpretation {
				interp++
			}
			if x.Score.Results {
				res++
			}
			if x.Score.Correct() {
				ok++
			} else if *verbose || len(notes) < 2 {
				notes = append(notes, fmt.Sprintf("run %d: %s", x.Record.Run, why(x.Score)))
			}
		}
		label := "correct"
		if q.InterpretationOnly() {
			label = "interpretation only, correct"
		}
		n := len(group)
		fmt.Fprintf(out, "%-26s %s  %s %d/%d  interpretation %d/%d  results %d/%d  %s\n", q.ID, q.Lang, label, ok, n, interp, n, res, n, statusText(statuses))
		for _, note := range notes {
			fmt.Fprintf(out, "    %s\n", note)
		}
	}
	sum := replay.Summarize(rs)
	filtered := s.only != "" || s.tag != ""
	fmt.Fprintf(out, "\ncorrect %s, interpretation-only questions %d/%d, invented figures %d, other house %d\n",
		sum.ShareText(), sum.InterpOnlyOK, sum.InterpOnly, sum.Invented, sum.CrossHouse)
	fmt.Fprintf(out, "templates after rejected figures (not in the gate): %s\n", sum.TemplatesText())
	fmt.Fprintf(out, "model's own text accepted (not in the gate): %s\n", sum.NativeText())
	if len(sum.AlwaysTemplate) > 0 {
		fmt.Fprintf(out, "questions answered by template in every repetition: %d (%s)\n",
			len(sum.AlwaysTemplate), strings.Join(sum.AlwaysTemplate, ", "))
	}
	fmt.Fprintf(out, "tokens %d (%.0f per answer), cost %.4f €, server time p50 %d ms, p95 %d ms\n",
		sum.Tokens, float64(sum.Tokens)/float64(max(sum.Answers, 1)), sum.CostEUR, sum.P50, sum.P95)
	if c := sum.Citations; c.Applicable > 0 {
		fmt.Fprintf(out, "location citations (not in the gate): %d applicable — %d complete, %d partial or unresolved, %d contradicting\n",
			c.Applicable, c.Complete, c.Partial, c.Contradicting)
	}
	if s.only == "" && s.tag == "" && m.ProviderRequests > 0 {
		fmt.Fprintf(out, "provider requests (recorded, not published): %d with %d findings\n", m.ProviderRequests, m.RequestFindings)
	}
	fmt.Fprintln(out, gateLine(sum, filtered))
	fmt.Fprintf(out, "replay: %d/%d scores equal to the stored ones\n", sum.Same, sum.Answers)
	if !sum.Pass || sum.Same != sum.Answers {
		return errFail
	}
	return nil
}

func show(args []string, out io.Writer) error {
	var s sel
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	s.register(fs, false)
	id := fs.String("id", "", "question id")
	name := fs.String("run", "", "run name (default: the newest)")
	n := fs.Int("n", 0, "only repetition n")
	verbose := fs.Bool("v", false, "also the answer's text, data blocks, and rows")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == "" {
		return errors.New("show needs -id (see list)")
	}
	s.only = *id
	qs, _, err := s.questions()
	if err != nil {
		return err
	}
	if len(qs) != 1 {
		return fmt.Errorf("-id %q selects %d questions: give one id", *id, len(qs))
	}
	r, err := s.run(*name)
	if err != nil {
		return err
	}
	rs, err := r.Rescore(qs)
	if err != nil {
		return err
	}
	if len(rs) == 0 {
		return fmt.Errorf("run %s has no answer to %s", r.Meta.Name, *id)
	}
	q := rs[0].Question
	fmt.Fprintf(out, "%s (%s): %s\n", q.ID, q.Lang, q.Question)
	for _, b := range q.Before {
		fmt.Fprintf(out, "  asked first: %s\n", b)
	}
	fmt.Fprintf(out, "accepted status: %s\n", strings.Join(q.Status, ", "))
	printExpected(out, "expected", q.Queries, rs[0].Expected)
	if q.Or != nil {
		printExpected(out, "or", q.Or.Queries, q.Or.Rows)
	}
	for _, x := range rs {
		if *n != 0 && x.Record.Run != *n {
			continue
		}
		a := x.Record.Answer
		fmt.Fprintf(out, "\nrun %d: %s, status %s", x.Record.Run, map[bool]string{true: "CORRECT", false: "WRONG"}[x.Score.Correct()], a.Status)
		fmt.Fprintf(out, " — interpretation %v, results %v, cited %v\n", x.Score.Interpretation, x.Score.Results, x.Score.Cited)
		if !x.Score.Correct() {
			fmt.Fprintf(out, "  why: %s\n", why(x.Score))
		}
		if c := x.Citation; c.Applicable {
			fmt.Fprintf(out, "  location citations: %s, %d of %d locations tied to their value\n", c.Class(), c.Confirmed, c.Locations)
		}
		for i, d := range a.Data {
			printBlock(out, i, d, *verbose)
		}

		if *verbose || !x.Score.Correct() {
			fmt.Fprintf(out, "  text: %s\n", indent(a.Text))
		}
		if !x.Same {
			fmt.Fprintf(out, "  NOTE: differs from the stored score: %+v\n", x.Record.Score)
		}
	}
	return nil
}

func printExpected(out io.Writer, label string, queries []refset.ExpectedQuery, rows []refset.Row) {
	for i, e := range queries {
		th := ""
		if e.Threshold != nil {
			th = fmt.Sprintf(" threshold %g", *e.Threshold)
		}
		locs := "not checked"
		if e.Locations != nil {
			locs = fmt.Sprint(e.Locations)
		}
		fmt.Fprintf(out, "%s query %d: %s  locations %s  group_by %v  %s → %s%s\n", label, i+1, strings.Join(e.Metrics, ", "),
			locs, e.GroupBy, e.Dates[0], e.Dates[1], th)
	}
	for _, r := range rows {
		fmt.Fprintf(out, "%s row: bucket %q group %q value %g\n", label, r.Bucket, r.Group, math.Round(r.Value*1e6)/1e6)
	}
}

func compare(args []string, out io.Writer) error {
	var s sel
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	s.register(fs, true)
	an := fs.String("a", "", "first run")
	bn := fs.String("b", "", "second run")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *an == "" || *bn == "" {
		return errors.New("compare needs -a and -b (run names)")
	}
	qs, _, err := s.questions()
	if err != nil {
		return err
	}
	ra, err := s.run(*an)
	if err != nil {
		return err
	}
	rb, err := s.run(*bn)
	if err != nil {
		return err
	}
	xa, err := ra.Rescore(qs)
	if err != nil {
		return err
	}
	xb, err := rb.Rescore(qs)
	if err != nil {
		return err
	}
	ga, gb := groupMap(xa), groupMap(xb)
	fmt.Fprintf(out, "%-26s %10s %10s\n", "question", *an, *bn)
	for _, q := range qs {
		a, b := correct(ga[q.ID]), correct(gb[q.ID])
		mark := ""
		switch {
		case a == "" || b == "":
			mark = "  (only in one run)"
		case ratio(ga[q.ID]) < ratio(gb[q.ID]):
			mark = "  better"
		case ratio(ga[q.ID]) > ratio(gb[q.ID]):
			mark = "  WORSE"
		}
		fmt.Fprintf(out, "%-26s %10s %10s%s\n", q.ID, a, b, mark)
	}
	sa, sb := replay.Summarize(xa), replay.Summarize(xb)
	fmt.Fprintf(out, "\n%-26s %10s %10s\n", "correct (scored questions)", shortShare(sa), shortShare(sb))
	fmt.Fprintf(out, "%-26s %10s %10s\n", "gate", passText(sa.Pass), passText(sb.Pass))
	return nil
}

func importCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	root := fs.String("runs", "runs", "directory of the recorded runs")
	from := fs.String("from", "", "answers.json of the agent's evaluation run")
	var m replay.Meta
	fs.StringVar(&m.Name, "name", "", "run name (a directory name)")
	fs.StringVar(&m.Label, "label", "", "what changed in this run")
	fs.StringVar(&m.Provider, "provider", "", "LLM provider")
	fs.StringVar(&m.Model, "model", "", "LLM model")
	fs.IntVar(&m.ProviderRequests, "requests", 0, "provider requests the run printed")
	fs.IntVar(&m.RequestFindings, "findings", 0, "findings in provider requests the run printed")
	clock := fs.String("clock", "", "when the run's data were loaded (RFC 3339; default: inferred from the answers)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" || m.Name == "" || strings.ContainsAny(m.Name, `/\. `) {
		return errors.New("import needs -from and -name (letters, digits, hyphens)")
	}
	b, err := os.ReadFile(*from)
	if err != nil {
		return err
	}
	var recs []replay.Record
	if err := json.Unmarshal(b, &recs); err != nil {
		return fmt.Errorf("%s: %w", *from, err)
	}
	// The agent's database ids mean nothing here.
	for i := range recs {
		recs[i].Answer.ExchangeID = 0
		recs[i].Answer.ConversationID = ""
	}
	t, err := time.Parse(time.RFC3339, *clock)
	if *clock == "" {
		t, err = replay.InferClock(recs)
	}
	if err != nil {
		return err
	}
	m.Clock = t.UTC().Format(time.RFC3339)
	dir := filepath.Join(*root, m.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := replay.WriteJSON(filepath.Join(dir, "answers.json"), recs); err != nil {
		return err
	}
	if err := replay.WriteJSON(filepath.Join(dir, "meta.json"), m); err != nil {
		return err
	}
	fmt.Fprintf(out, "imported %d answers into %s, clock %s\nnext: chateval freeze -run %s, then chateval replay -run %s -store\n", len(recs), dir, m.Clock, m.Name, m.Name)
	return nil
}

func freeze(args []string, out io.Writer) error {
	var s sel
	fs := flag.NewFlagSet("freeze", flag.ContinueOnError)
	s.register(fs, false)
	name := fs.String("run", "", "run name; \"all\" for every run")
	check := fs.Bool("check", false, "compare with the frozen expected.json instead of writing it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" || *name == "" {
		return errors.New("freeze needs -run and DATABASE_URL (a disposable database named iot_eval or chateval)")
	}
	names := []string{*name}
	if *name == "all" {
		var err error
		if names, err = replay.Names(s.root); err != nil {
			return err
		}
	}
	qs, err := refset.Questions()
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	failed := false
	for _, n := range names {
		dir := filepath.Join(s.root, n)
		var m replay.Meta
		b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return err
		}
		clock, err := time.Parse(time.RFC3339, m.Clock)
		if err != nil {
			return fmt.Errorf("%s: clock: %w", n, err)
		}
		e, err := groundtruth.Compute(ctx, conn, clock, qs)
		if err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
		p := filepath.Join(dir, "expected.json")
		if !*check {
			if err := replay.WriteJSON(p, e); err != nil {
				return err
			}
			fmt.Fprintf(out, "%s: ground truth of %d questions at %s → %s\n", n, len(e.Questions), e.Clock, p)
			continue
		}
		var frozen replay.Expected
		b, err = os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &frozen); err != nil {
			return err
		}
		if diffs := replay.Diff(frozen, e); len(diffs) > 0 {
			failed = true
			for _, d := range diffs {
				fmt.Fprintf(out, "%s: %s differs\n", n, d)
			}
			continue
		}
		fmt.Fprintf(out, "%s: frozen ground truth equals the one computed now from the raw tables\n", n)
	}
	if failed {
		return errFail
	}
	return nil
}

func byQuestion(rs []replay.Result) [][]replay.Result {
	var out [][]replay.Result
	for _, r := range rs {
		if len(out) == 0 || out[len(out)-1][0].Question.ID != r.Question.ID {
			out = append(out, nil)
		}
		out[len(out)-1] = append(out[len(out)-1], r)
	}
	return out
}

func groupMap(rs []replay.Result) map[string][]replay.Result {
	m := map[string][]replay.Result{}
	for _, g := range byQuestion(rs) {
		m[g[0].Question.ID] = g
	}
	return m
}

func correct(g []replay.Result) string {
	if len(g) == 0 {
		return ""
	}
	ok := 0
	for _, r := range g {
		if r.Score.Correct() {
			ok++
		}
	}
	return fmt.Sprintf("%d/%d", ok, len(g))
}

func ratio(g []replay.Result) float64 {
	if len(g) == 0 {
		return 0
	}
	ok := 0
	for _, r := range g {
		if r.Score.Correct() {
			ok++
		}
	}
	return float64(ok) / float64(len(g))
}

func why(s refset.Score) string {
	parts := append([]string{}, s.Notes...)
	for _, f := range s.Invented {
		parts = append(parts, "invented "+f)
	}
	for _, d := range s.Misdated {
		parts = append(parts, "date outside the period: "+d)
	}
	parts = append(parts, s.CrossHouse...)
	return strings.Join(parts, "; ")
}

func statusText(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, m[k])
	}
	return strings.Join(parts, ", ")
}

func passText(ok bool) string { return map[bool]string{true: "PASS", false: "FAIL"}[ok] }

// shortShare is the share of correct answers as compare's table writes it.
func shortShare(s replay.Summary) string {
	share, ok := s.Share()
	if !ok {
		return "N/A"
	}
	return fmt.Sprintf("%.1f%%", share*100)
}

// gateLine writes the gate's verdict. On a selection of the questions it
// says so: the run's own verdict is the one over every question. With no
// answer scored for its results, the share is not available and only the
// other two conditions are checked.
func gateLine(sum replay.Summary, selection bool) string {
	label := "gate"
	if selection {
		label = "gate on this selection"
	}
	share := fmt.Sprintf("≥ %.0f %% correct", replay.MinCorrect*100)
	if _, ok := sum.Share(); !ok {
		share += ": N/A"
	}
	return fmt.Sprintf("%s (%s, 0 invented figures, 0 from the other house): %s", label, share, passText(sum.Pass))
}

func indent(s string) string { return strings.ReplaceAll(s, "\n", "\n        ") }

// printBlock prints one data block of an answer: its interpretation and,
// with rows, its rows.
func printBlock(out io.Writer, i int, d chat.DataBlock, rows bool) {
	in := d.Interpreted
	ms := make([]string, len(in.Metrics))
	for j, m := range in.Metrics {
		ms[j] = m.Metric + "." + m.Aggregation
	}
	th := ""
	if in.Threshold != nil {
		th = fmt.Sprintf(" threshold %g", *in.Threshold)
	}
	fmt.Fprintf(out, "  block %d: %s  locations %v  kinds %v  group_by %v  %s → %s (%s)%s, %d rows\n", i+1, strings.Join(ms, ", "),
		in.Locations, in.LocationKinds, in.GroupBy, in.Period.Start, in.Period.End, in.Period.Grain, th, len(d.Rows))
	if rows {
		for _, row := range d.Rows {
			b, _ := json.Marshal(row)
			fmt.Fprintf(out, "      %s\n", b)
		}
	}
}
