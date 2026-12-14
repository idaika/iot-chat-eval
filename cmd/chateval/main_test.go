package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/idaika/iot-chat-eval/replay"
)

func replayArgs(root string, extra ...string) []string {
	return append([]string{"-runs", root, "-tags", filepath.Join("..", "..", "refset", "tags.yaml"), "-run", testRun}, extra...)
}

// changeRecords loads the copied run, changes its records, and writes them.
func changeRecords(t *testing.T, root string, change func(rs []replay.Record)) {
	t.Helper()
	r, err := replay.Load(filepath.Join(root, testRun))
	if err != nil {
		t.Fatal(err)
	}
	change(r.Records)
	if err := replay.WriteJSON(filepath.Join(root, testRun, "answers.json"), r.Records); err != nil {
		t.Fatal(err)
	}
}

// replay exits with 3 when the gate fails or a score differs from the stored
// one, and with 0 otherwise, also on a selection of interpretation-only
// questions, whose share is not available.
func TestReplayExitCodes(t *testing.T) {
	root := t.TempDir()
	copyRun(t, root, testRun)
	for _, c := range []struct {
		name  string
		args  []string
		lines []string
	}{
		{"every question", nil, []string{
			"correct 147/150 (98.0 %)",
			"templates after rejected figures (not in the gate): 48/160 (30.0 %)",
			"model's own text accepted (not in the gate): 97/145 (66.9 %)",
			"questions answered by template in every repetition: 9 (avg-month-en, avg-range-es, avg-yesterday-es, daily-last-7-es, daily-range-en, follow-up-days-es, hours-above-en, min-date-en, number-word-name-es)",
			"location citations (not in the gate): 28 applicable — 25 complete, 3 partial or unresolved, 0 contradicting",
			"gate (≥ 90 % correct, 0 invented figures, 0 from the other house): PASS",
			"replay: 160/160 scores equal to the stored ones"}},
		{"interpretation only", []string{"-only", "association-es"}, []string{
			"correct N/A,",
			"templates after rejected figures (not in the gate): 0/5 (0.0 %)",
			"gate on this selection (≥ 90 % correct: N/A, 0 invented figures, 0 from the other house): PASS"}},
		{"a tag", []string{"-tag", "comparison"}, []string{
			"gate on this selection (≥ 90 % correct, 0 invented figures, 0 from the other house): PASS"}},
	} {
		var out strings.Builder
		if err := replayCmd(replayArgs(root, c.args...), &out); err != nil {
			t.Errorf("%s: %v\n%s", c.name, err, out.String())
		}
		for _, l := range c.lines {
			if !strings.Contains(out.String(), l) {
				t.Errorf("%s: no %q in\n%s", c.name, l, out.String())
			}
		}
		if strings.Contains(out.String(), "provider requests") != (c.args == nil) {
			t.Errorf("%s: provider requests shown on a selection, or hidden on the run", c.name)
		}
	}

	// A stored score that differs.
	changeRecords(t, root, func(rs []replay.Record) { rs[0].Score.Notes = append(rs[0].Score.Notes, "changed") })
	var out strings.Builder
	if err := replayCmd(replayArgs(root), &out); !errors.Is(err, errFail) || !strings.Contains(out.String(), "159/160 scores equal") {
		t.Errorf("a changed stored score: %v\n%s", err, out.String())
	}

	// The figures taken out of every text: the gate fails.
	copyRun(t, root, testRun)
	changeRecords(t, root, func(rs []replay.Record) {
		for i := range rs {
			rs[i].Answer.Text = "No figures."
		}
	})
	out.Reset()
	if err := replayCmd(replayArgs(root), &out); !errors.Is(err, errFail) || !strings.Contains(out.String(), "from the other house): FAIL") {
		t.Errorf("a failing gate: %v\n%s", err, out.String())
	}
}
