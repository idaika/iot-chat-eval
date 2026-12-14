package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/idaika/iot-chat-eval/agent"
	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/groundtruth"
	"github.com/idaika/iot-chat-eval/refset"
	"github.com/idaika/iot-chat-eval/replay"
)

// multi is a repeatable string flag.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, " / ") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// live is what ask and run share: the database loaded at the clock, the
// ground truth, the places, and the model.
type live struct {
	conn     *pgx.Conn
	clock    time.Time
	expected replay.Expected
	cfg      agent.Config
	model    agent.Completer
}

func openLive(ctx context.Context, qs []refset.Question) (*live, error) {
	cfg, err := agent.ConfigFromEnv()
	if err != nil {
		return nil, fmt.Errorf("the reference agent's model (see docs/reference-agent.md):\n%w", err)
	}
	model, err := agent.New(cfg)
	if err != nil {
		return nil, err
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return nil, errors.New("DATABASE_URL is required: a disposable PostgreSQL database named chateval or iot_eval (see docs/reference-agent.md)")
	}
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return nil, err
	}
	// The data run up to the current hour; the ground truth is computed at the
	// same clock.
	clock := time.Now().UTC().Truncate(time.Second)
	e, err := groundtruth.Compute(ctx, conn, clock, qs)
	if err != nil {
		conn.Close(ctx)
		return nil, err
	}
	return &live{conn: conn, clock: clock, expected: e, cfg: cfg, model: model}, nil
}

func (l *live) conversation(ctx context.Context) (*agent.Conversation, error) {
	places, tz, err := agent.LoadPlaces(ctx, l.conn)
	if err != nil {
		return nil, err
	}
	return &agent.Conversation{Model: l.model, Tool: &agent.Tool{Conn: l.conn, Places: places, TimeZone: tz}, Now: l.clock}, nil
}

// answer asks q's earlier questions and then q in a new conversation.
func (l *live) answer(ctx context.Context, lang string, before []string, question string) (chat.Answer, int, time.Duration, error) {
	c, err := l.conversation(ctx)
	if err != nil {
		return chat.Answer{}, 0, 0, err
	}
	tokens := 0
	start := time.Now()
	for _, b := range before {
		t, err := c.Ask(ctx, lang, b)
		if err != nil {
			return chat.Answer{}, 0, 0, err
		}
		tokens += t.Tokens
	}
	t, err := c.Ask(ctx, lang, question)
	return t.Answer, tokens + t.Tokens, time.Since(start), err
}

func (l *live) other() refset.Other {
	return refset.Other{Names: l.expected.Other.Names, Values: l.expected.Other.Values}
}

// freeQuestion scores a question outside the reference set on the checks
// that need no expected answer: invented figures and the other house.
func freeQuestion(lang, question string) refset.Question {
	return refset.Question{ID: "free", Lang: lang, Question: question,
		Status: []string{chat.StatusAnswered, chat.StatusClarification, chat.StatusUnanswerable}}
}

func ask(args []string, out io.Writer) error {
	var s sel
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	s.register(fs, true)
	lang := fs.String("lang", "es", "language of a free question: es or en")
	var before multi
	fs.Var(&before, "before", "an earlier question of the same conversation (repeatable)")
	verbose := fs.Bool("v", false, "also every data block and its rows")
	if err := fs.Parse(args); err != nil {
		return err
	}
	free := strings.Join(fs.Args(), " ")
	if (free == "") == (s.only == "" && s.tag == "") {
		return errors.New(`ask needs a question ("...") or -only/-tag with reference-set questions`)
	}
	var qs []refset.Question
	var err error
	if free == "" {
		if qs, _, err = s.questions(); err != nil {
			return err
		}
	}
	ctx := context.Background()
	l, err := openLive(ctx, qs)
	if err != nil {
		return err
	}
	defer l.conn.Close(ctx)
	fmt.Fprintf(out, "agent: reference agent, %s (%s at %s); data clock %s\n", l.cfg.Model, l.cfg.Provider, l.cfg.Host(), l.clock.Format(time.RFC3339))
	if free != "" {
		qs = []refset.Question{freeQuestion(*lang, free)}
		qs[0].Before = before
	}
	var rs []replay.Result
	for _, q := range qs {
		a, tokens, took, err := l.answer(ctx, q.Lang, q.Before, q.Question)
		if err != nil {
			return fmt.Errorf("%s: %w", q.ID, err)
		}
		var expected []refset.Row
		if q.ID != "free" {
			qq := q
			if expected, err = replay.Apply(&qq, l.expected.Questions[q.ID]); err != nil {
				return err
			}
			q = qq
		}
		sc := refset.ScoreAnswer(q, a, expected, l.other())
		fmt.Fprintf(out, "\n%s (%s): %s\n", q.ID, q.Lang, q.Question)
		for _, b := range q.Before {
			fmt.Fprintf(out, "  asked first: %s\n", b)
		}
		fmt.Fprintf(out, "  status %s, %d tokens, %.1f s\n  text: %s\n", a.Status, tokens, took.Seconds(), indent(a.Text))
		for i, d := range a.Data {
			printBlock(out, i, d, *verbose)
		}
		label := "verdict"
		if q.ID == "free" {
			label = "verdict (no expected answer: invented figures and the other house only)"
		}
		fmt.Fprintf(out, "  %s: %s\n", label, map[bool]string{true: "CORRECT", false: "WRONG — " + why(sc)}[sc.Correct()])
		rs = append(rs, replay.Result{Question: q, Score: sc,
			Record: replay.Record{ID: q.ID, Run: 1, Answer: a, Tokens: tokens, ServerMS: int(took.Milliseconds())}})
	}
	if free != "" {
		if !rs[0].Score.Correct() {
			return errFail
		}
		return nil
	}
	// The same summary and gate as replay's, for the questions asked.
	sum := replay.Summarize(rs)
	fmt.Fprintf(out, "\nreference agent, %s, %d questions asked once\n", l.cfg.Model, len(rs))
	fmt.Fprintf(out, "correct %s, interpretation-only questions %d/%d, invented figures %d, other house %d\n",
		sum.ShareText(), sum.InterpOnlyOK, sum.InterpOnly, sum.Invented, sum.CrossHouse)
	fmt.Fprintf(out, "tokens %d (%.0f per answer), time p50 %d ms, p95 %d ms\n",
		sum.Tokens, float64(sum.Tokens)/float64(max(sum.Answers, 1)), sum.P50, sum.P95)
	fmt.Fprintln(out, gateLine(sum, false))
	if !sum.Pass {
		return errFail
	}
	return nil
}

func runCmd(args []string, out io.Writer) error {
	var s sel
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	s.register(fs, true)
	name := fs.String("name", "", "run name: a directory under -runs (letters, digits, hyphens)")
	label := fs.String("label", "Reference agent", "what this run is")
	n := fs.Int("n", 5, "times each question is asked")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || strings.ContainsAny(*name, `/\. `) || *n < 1 || *n > 20 {
		return errors.New("run needs -name (letters, digits, hyphens) and -n from 1 to 20")
	}
	dir := filepath.Join(s.root, *name)
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s exists: choose another -name", dir)
	}
	qs, _, err := s.questions()
	if err != nil {
		return err
	}
	ctx := context.Background()
	l, err := openLive(ctx, qs)
	if err != nil {
		return err
	}
	defer l.conn.Close(ctx)
	fmt.Fprintf(out, "run %s: %d questions × %d, reference agent, %s (%s at %s)\n", *name, len(qs), *n, l.cfg.Model, l.cfg.Provider, l.cfg.Host())
	var recs []replay.Record
	for _, q := range qs {
		for i := 1; i <= *n; i++ {
			a, tokens, took, err := l.answer(ctx, q.Lang, q.Before, q.Question)
			if err != nil {
				return fmt.Errorf("%s run %d: %w", q.ID, i, err)
			}
			recs = append(recs, replay.Record{ID: q.ID, Run: i, Answer: a, Tokens: tokens, ServerMS: int(took.Milliseconds())})
		}
		fmt.Fprintf(out, "  %s done\n", q.ID)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	m := replay.Meta{Name: *name, Label: *label, Provider: l.cfg.Provider + " (" + l.cfg.Host() + ")", Model: l.cfg.Model, Clock: l.clock.Format(time.RFC3339)}
	for _, w := range []struct {
		file string
		v    any
	}{{"meta.json", m}, {"answers.json", recs}, {"expected.json", l.expected}} {
		if err := replay.WriteJSON(filepath.Join(dir, w.file), w.v); err != nil {
			return err
		}
	}
	fmt.Fprintln(out)
	// Score and store, then print it as replay does.
	return replayCmd([]string{"-runs", s.root, "-tags", s.tags, "-run", *name, "-store", "-only", s.only, "-tag", s.tag}, out)
}
