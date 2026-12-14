package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/idaika/iot-chat-eval/agent"
	"github.com/idaika/iot-chat-eval/conversations"
	"github.com/idaika/iot-chat-eval/judge"
	"github.com/idaika/iot-chat-eval/replay"
)

const conversationsUsage = `usage: chateval conversations <command> [flags]

The conversations simulate the chat's real use: synthetic questions with no
expected answer (conversations/questions.yaml), the reference agent's answers
(conversations/log.json), and a 👎 where a user would mark one.

commands:
  record   ask the reference agent the questions not recorded yet (DATABASE_URL, AGENT_*)
  rate     mark an exchange 👎 or 👍, or clear its rating
  judge    run the interpretation judge on chosen exchanges (JUDGE_*; needs a passed calibration)
  list     the exchanges, with the local checks and the judge's verdicts
`

func conversationsCmd(args []string, out io.Writer) error {
	cmds := map[string]func([]string, io.Writer) error{
		"record": recordCmd, "rate": rateCmd, "judge": judgeConversationsCmd, "list": listConversationsCmd,
	}
	if len(args) == 0 || cmds[args[0]] == nil {
		fmt.Fprint(os.Stderr, conversationsUsage)
		return flag.ErrHelp
	}
	return cmds[args[0]](args[1:], out)
}

// files are the conversations' files.
type files struct{ questions, log, judged, calibrations string }

func (f *files) register(flags *flag.FlagSet) {
	flags.StringVar(&f.questions, "questions", conversations.QuestionsFile, "the conversations' questions")
	flags.StringVar(&f.log, "log", conversations.LogFile, "the recorded exchanges")
	flags.StringVar(&f.judged, "judged", conversations.JudgedFile, "the judge's verdicts on exchanges")
	flags.StringVar(&f.calibrations, "calibrations", calibrationsDir, "directory of the judge's calibration records")
}

// recordCmd asks the reference agent every conversation that is not in the
// log yet. A conversation is recorded whole, so follow-ups keep their
// context.
func recordCmd(args []string, out io.Writer) error {
	var f files
	flags := flag.NewFlagSet("conversations record", flag.ContinueOnError)
	f.register(flags)
	if err := flags.Parse(args); err != nil {
		return err
	}
	qs, err := conversations.LoadQuestions(f.questions)
	if err != nil {
		return err
	}
	log := &conversations.Log{}
	if _, err := os.Stat(f.log); err == nil {
		if log, err = conversations.LoadLog(f.log); err != nil {
			return err
		}
	}
	var todo [][]conversations.Question
	for _, conv := range conversations.Conversations(qs) {
		all, some := log.Recorded(conv)
		switch {
		case all:
		case some:
			return fmt.Errorf("conversation %s is partly in %s: remove its exchanges to record it again", conv[0].Conversation, f.log)
		default:
			todo = append(todo, conv)
		}
	}
	if len(todo) == 0 {
		fmt.Fprintf(out, "every conversation of %s is recorded in %s\n", f.questions, f.log)
		return nil
	}
	ctx := context.Background()
	l, err := openLive(ctx, nil)
	if err != nil {
		return err
	}
	defer l.conn.Close(ctx)
	agentName := fmt.Sprintf("reference agent, %s (%s at %s)", l.cfg.Model, l.cfg.Provider, l.cfg.Host())
	if log.Agent != "" && log.Agent != agentName {
		fmt.Fprintf(out, "note: %s was recorded by %s\n", f.log, log.Agent)
	}
	log.Agent = agentName
	fmt.Fprintf(out, "%s; data clock %s\n", agentName, l.clock.Format(time.RFC3339))
	for _, conv := range todo {
		c, err := l.conversation(ctx)
		if err != nil {
			return err
		}
		var before []string
		for _, q := range conv {
			t, err := c.Ask(ctx, q.Lang, q.Question)
			if err != nil {
				return fmt.Errorf("%s: %w", q.ID, err)
			}
			e := conversations.Exchange{ID: q.ID, Conversation: q.Conversation, AskedAt: l.clock.Format(time.RFC3339),
				TimeZone: c.Tool.TimeZone.String(), Lang: q.Lang, Before: append([]string(nil), before...), Question: q.Question,
				Status: t.Answer.Status, Text: t.Answer.Text}
			for _, d := range t.Answer.Data {
				e.Interpreted = append(e.Interpreted, d.Interpreted)
			}
			log.Exchanges = append(log.Exchanges, e)
			before = append(before, q.Question)
			fmt.Fprintf(out, "  %s: %s\n", q.ID, e.Status)
		}
	}
	if err := replay.WriteJSON(f.log, log); err != nil {
		return err
	}
	fmt.Fprintf(out, "recorded %d conversations in %s. Mark a 👎 with: chateval conversations rate -id <id> -down\n", len(todo), f.log)
	return nil
}

func rateCmd(args []string, out io.Writer) error {
	var f files
	flags := flag.NewFlagSet("conversations rate", flag.ContinueOnError)
	f.register(flags)
	id := flags.String("id", "", "the exchange's id")
	down := flags.Bool("down", false, "👎")
	up := flags.Bool("up", false, "👍")
	clear := flags.Bool("clear", false, "no rating")
	if err := flags.Parse(args); err != nil {
		return err
	}
	n := 0
	for _, b := range []bool{*down, *up, *clear} {
		if b {
			n++
		}
	}
	if *id == "" || n != 1 {
		return errors.New("rate needs -id and one of -down, -up, -clear")
	}
	log, err := conversations.LoadLog(f.log)
	if err != nil {
		return err
	}
	e := log.Find(*id)
	if e == nil {
		return fmt.Errorf("no exchange %q in %s", *id, f.log)
	}
	switch {
	case *down:
		e.Rating = conversations.ThumbsDown
	case *up:
		e.Rating = conversations.ThumbsUp
	default:
		e.Rating = conversations.NoRating
	}
	if err := replay.WriteJSON(f.log, log); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: %s\n", *id, ratingText(e.Rating))
	return nil
}

func ratingText(r int) string {
	switch r {
	case conversations.ThumbsDown:
		return "👎"
	case conversations.ThumbsUp:
		return "👍"
	}
	return "·"
}

// selectExchanges keeps the exchanges matching every given filter: 👎,
// not judged by the judge fp, or ids (patterns).
func selectExchanges(log *conversations.Log, judged *conversations.Judged, cat judge.Catalog, fp string,
	thumbsDown, unjudged bool, only string) ([]conversations.Exchange, error) {
	var pats []string
	if only != "" {
		for _, p := range strings.Split(only, ",") {
			pats = append(pats, strings.TrimSpace(p))
		}
	}
	var out []conversations.Exchange
	for _, e := range log.Exchanges {
		if thumbsDown && e.Rating != conversations.ThumbsDown {
			continue
		}
		if unjudged {
			in, err := e.Input()
			if err != nil {
				return nil, err
			}
			if judged.JudgedBy(e.ID, judge.Build(in, cat).SHA256(), fp) {
				continue
			}
		}
		if len(pats) > 0 {
			ok := false
			for _, p := range pats {
				if m, err := path.Match(p, e.ID); err != nil {
					return nil, fmt.Errorf("pattern %q: %w", p, err)
				} else if m {
					ok = true
				}
			}
			if !ok {
				continue
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// judgeConversationsCmd stands for the review page's button: it runs the
// judge on the exchanges chosen, only with a judge whose fingerprint has a
// passed calibration.
func judgeConversationsCmd(args []string, out io.Writer) error {
	var f files
	flags := flag.NewFlagSet("conversations judge", flag.ContinueOnError)
	f.register(flags)
	thumbsDown := flags.Bool("thumbs-down", false, "the exchanges marked 👎")
	unjudged := flags.Bool("unjudged", false, "the exchanges this judge has not judged yet")
	only := flags.String("only", "", "exchange ids or patterns, comma separated")
	timeout := flags.Duration("timeout", 90*time.Second, "time limit of one judge call")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !*thumbsDown && !*unjudged && *only == "" {
		return errors.New("choose the exchanges: -thumbs-down, -unjudged, -only ids (they combine)")
	}
	setup, configured, err := judgeSetup()
	if err != nil {
		return err
	}
	if !configured {
		return errors.New("the judge's model is not configured: set JUDGE_PROVIDER and JUDGE_MODEL, or JUDGE_MODELS (see docs/judge.md)")
	}
	cat := judge.DefaultCatalog()
	// The gate comes before any call: by hand, JUDGE_MODEL must have a passed
	// calibration; from a list, the cheapest model that has one is used.
	var (
		cfg      agent.Config
		fp       judge.Fingerprint
		cal      judge.Calibration
		warnings []string
		refusals []string
	)
	for _, c := range setup.Configs() {
		fp = judge.NewFingerprint(c)
		if cal, warnings, err = judge.Authorize(f.calibrations, fp, cat); err == nil {
			cfg = c
			break
		}
		refusals = append(refusals, err.Error())
	}
	if err != nil {
		if setup.Automatic() {
			return fmt.Errorf("refused: no model of JUDGE_MODELS has a passed calibration; run `chateval calibrate -escalate`\n%s", strings.Join(refusals, "\n"))
		}
		return fmt.Errorf("refused: %w", err)
	}
	log, err := conversations.LoadLog(f.log)
	if err != nil {
		return err
	}
	judged, err := conversations.LoadJudged(f.judged)
	if err != nil {
		return err
	}
	chosen, err := selectExchanges(log, judged, cat, fp.ID, *thumbsDown, *unjudged, *only)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "judge %s\ncalibrated on %s at a threshold of %.0f %% (%s)\n", fp, cal.RunNames(), cal.Threshold*100, cal.Date)
	for _, w := range warnings {
		fmt.Fprintf(out, "WARNING: %s\n", w)
	}
	model, err := newCompleter(cfg)
	if err != nil {
		return err
	}
	j := &judge.Judge{Model: model, Catalog: cat, Timeout: *timeout}
	judged.Judges[fp.ID] = fp
	date := today().UTC().Format("2006-01-02")
	ctx := context.Background()
	fmt.Fprintf(out, "%d exchanges chosen\n\n", len(chosen))
	for _, e := range chosen {
		in, err := e.Input()
		if err != nil {
			return err
		}
		if !in.Judgeable() {
			fmt.Fprintf(out, "%-22s status %s: nothing to judge\n", e.ID, e.Status)
			continue
		}
		req := judge.Build(in, cat)
		var v judge.Verdict
		if findings := judge.Scan(req, cat, e.Text); len(findings) > 0 {
			v = judge.Verdict{Error: judge.ErrBlocked(findings).Error()}
		} else {
			v = j.Ask(ctx, req)
		}
		judged.Verdicts[e.ID] = conversations.ExchangeVerdict{Judge: fp.ID, Input: req.SHA256(), Date: date, Verdict: v}
		fmt.Fprintf(out, "%-22s %-10s %s\n", e.ID, v, reasonOf(v))
	}
	return replay.WriteJSON(f.judged, judged)
}

// listConversationsCmd stands for the review page's list and its filter.
func listConversationsCmd(args []string, out io.Writer) error {
	var f files
	flags := flag.NewFlagSet("conversations list", flag.ContinueOnError)
	f.register(flags)
	flagged := flags.Bool("flagged", false, "only the exchanges flagged by a local check or the judge")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if _, err := os.Stat(f.log); os.IsNotExist(err) {
		return fmt.Errorf("no conversations recorded in %s yet: run `chateval conversations record` (see docs/judge.md)", f.log)
	}
	log, err := conversations.LoadLog(f.log)
	if err != nil {
		return err
	}
	judged, err := conversations.LoadJudged(f.judged)
	if err != nil {
		return err
	}
	cat := judge.DefaultCatalog()
	calibrated := map[string]bool{}
	cals, err := judge.Calibrations(f.calibrations)
	if err != nil {
		return err
	}
	for _, c := range cals {
		calibrated[c.Fingerprint.ID] = c.Passed
	}
	nFlagged := 0
	for _, e := range log.Exchanges {
		flags, err := conversations.Checks(e, cat)
		if err != nil {
			return err
		}
		in, err := e.Input()
		if err != nil {
			return err
		}
		var lines []string
		for _, fl := range flags {
			lines = append(lines, "check "+fl.String())
		}
		mismatch := false
		if v, ok := judged.Verdicts[e.ID]; ok {
			stale := ""
			if v.Input != judge.Build(in, cat).SHA256() {
				stale = ", on an older version of this exchange"
			}
			advisory := ""
			if !calibrated[v.Judge] {
				advisory = ", judge not calibrated: advisory"
			}
			lines = append(lines, fmt.Sprintf("judge %s: %s %s (%s%s%s)", v.Judge, v.Verdict, reasonOf(v.Verdict), v.Date, stale, advisory))
			mismatch = v.Verdict.Judged && !v.Verdict.Matches
		}
		isFlagged := len(flags) > 0 || mismatch
		if isFlagged {
			nFlagged++
		}
		if *flagged && !isFlagged {
			continue
		}
		fmt.Fprintf(out, "%-22s %s %-13s %s\n", e.ID, ratingText(e.Rating), e.Status, e.Question)
		for _, l := range lines {
			fmt.Fprintf(out, "    %s\n", l)
		}
	}
	fmt.Fprintf(out, "\n%d exchanges, %d flagged; %s\n", len(log.Exchanges), nFlagged, log.Agent)
	return nil
}
