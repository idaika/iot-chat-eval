// Package judge is the interpretation judge: a model that reads a question
// and the queries the chat's first model call chose for it, with the house's
// places replaced by aliases, and says whether they match.
//
// It never sees the reference set's expected interpretation or rows, the
// data, the answer text, figures, or SQL: comparing against the expected
// interpretation is the scorer's job, and the judge exists for conversations
// where there is none. It is calibrated against the scorer's verdict on the
// reference set (Calibrate) and advisory: it never changes a score, the gate,
// or an exit code of replay.
package judge

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/idaika/iot-chat-eval/agent"
	"github.com/idaika/iot-chat-eval/refset"
)

//go:embed prompt.md
var prompt string

// verdictTool is how the judge answers.
var verdictTool = agent.ToolSpec{
	Name:        "verdict",
	Description: "Your verdict on the chat's reading of the question.",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"matches": map[string]any{"type": "boolean", "description": "true when the queries are a correct reading of the question"},
			"reason":  map[string]any{"type": "string", "description": "one or two short sentences in English"},
		},
		"required": []string{"matches", "reason"},
	},
}

// PromptSHA256 is the hash of the judge's prompt and its verdict tool: a
// change to either is a new judge.
func PromptSHA256() string {
	tool, _ := json.Marshal(verdictTool)
	h := sha256.Sum256(append([]byte(prompt+"\n"), tool...))
	return hex.EncodeToString(h[:])
}

// Fingerprint identifies a judge: its provider, endpoint, model, sampling,
// and prompt. A calibration holds only for the judge with its fingerprint.
type Fingerprint struct {
	ID          string   `json:"id"`
	Provider    string   `json:"provider"`
	Host        string   `json:"host"`
	Model       string   `json:"model"`
	Temperature *float64 `json:"temperature,omitempty"`
	Effort      string   `json:"effort,omitempty"`
	Prompt      string   `json:"prompt_sha256"`
	// Input is the version of the input's format, InputFormat.
	Input string `json:"input_format,omitempty"`
}

// InputFormat versions what the judge is shown besides the prompt: how
// Render writes the question, the calendar, and the queries. It is part of
// the fingerprint, so a change of the format needs a new calibration. A test
// pins the rendered input to it: when the test fails, raise the version.
const InputFormat = "1"

// NewFingerprint is the fingerprint of the judge cfg configures.
func NewFingerprint(cfg agent.Config) Fingerprint {
	f := Fingerprint{Provider: cfg.Provider, Host: cfg.Host(), Model: cfg.Model, Temperature: cfg.Temperature,
		Effort: cfg.Effort, Prompt: PromptSHA256(), Input: InputFormat}
	f.ID = f.id()
	return f
}

func (f Fingerprint) id() string {
	f.ID = ""
	b, _ := json.Marshal(f)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// Valid reports whether ID is the hash of the other fields.
func (f Fingerprint) Valid() bool { return f.ID != "" && f.ID == f.id() }

// String names the judge for people.
func (f Fingerprint) String() string {
	s := fmt.Sprintf("%s %s at %s, prompt %.8s", f.Provider, f.Model, f.Host, f.Prompt)
	if f.Input != "" {
		s += ", input format " + f.Input
	}
	if f.Temperature != nil {
		s += fmt.Sprintf(", temperature %g", *f.Temperature)
	}
	if f.Effort != "" {
		s += ", effort " + f.Effort
	}
	return s + " (judge " + f.ID + ")"
}

// Differences names the fields in which g differs from f.
func (f Fingerprint) Differences(g Fingerprint) []string {
	var out []string
	add := func(name, a, b string) {
		if a != b {
			out = append(out, fmt.Sprintf("%s %q, not %q", name, b, a))
		}
	}
	add("provider", f.Provider, g.Provider)
	add("host", f.Host, g.Host)
	add("model", f.Model, g.Model)
	t := func(p *float64) string {
		if p == nil {
			return ""
		}
		return fmt.Sprint(*p)
	}
	add("temperature", t(f.Temperature), t(g.Temperature))
	add("effort", f.Effort, g.Effort)
	if f.Prompt != g.Prompt {
		out = append(out, "another prompt")
	}
	add("input format", f.Input, g.Input)
	return out
}

// Setup is how the judge's model is chosen. By hand (the default), one
// model: JUDGE_MODEL. Automatically, a list of models of one provider,
// cheapest first: JUDGE_MODELS. Then `calibrate -escalate` examines them in
// order until one passes, and conversations are judged by the cheapest one
// that passed. The other variables (JUDGE_PROVIDER, JUDGE_BASE_URL,
// JUDGE_API_KEY, JUDGE_TEMPERATURE, JUDGE_EFFORT, JUDGE_MAX_TOKENS) apply to
// every model.
type Setup struct {
	Base   agent.Config
	Models []string // JUDGE_MODELS; empty by hand
}

// SetupFromEnv reads the judge's setup; configured reports whether any of
// JUDGE_PROVIDER, JUDGE_MODEL, or JUDGE_MODELS is set.
func SetupFromEnv() (s Setup, configured bool, err error) {
	if s.Base, err = agent.ReadEnvPrefix("JUDGE"); err != nil {
		return s, true, err
	}
	for _, m := range strings.Split(os.Getenv("JUDGE_MODELS"), ",") {
		if m = strings.TrimSpace(m); m != "" && !slices.Contains(s.Models, m) {
			s.Models = append(s.Models, m)
		}
	}
	configured = s.Base.Provider != "" || s.Base.Model != "" || len(s.Models) > 0
	if !configured {
		return s, false, nil
	}
	if s.Base.Model != "" && len(s.Models) > 0 {
		return s, true, errors.New("set JUDGE_MODEL (one model, by hand) or JUDGE_MODELS (a list, automatic), not both")
	}
	if len(s.Models) > 0 {
		return s, true, s.Config(s.Models[0]).Validate()
	}
	return s, true, s.Base.Validate()
}

// Automatic reports whether the judge is chosen from a list.
func (s Setup) Automatic() bool { return len(s.Models) > 0 }

// Config is the configuration of one model of the setup.
func (s Setup) Config(model string) agent.Config {
	c := s.Base
	c.Model = model
	return c
}

// Configs are the setup's models, cheapest first; one by hand.
func (s Setup) Configs() []agent.Config {
	if !s.Automatic() {
		return []agent.Config{s.Base}
	}
	var out []agent.Config
	for _, m := range s.Models {
		out = append(out, s.Config(m))
	}
	return out
}

// Verdict is the judge's answer for one interpretation. Judged is false when
// the provider failed, timed out, or gave no verdict: the answer is then
// "not judged", and Error says why.
type Verdict struct {
	Judged  bool   `json:"judged"`
	Matches bool   `json:"matches"`
	Reason  string `json:"reason,omitempty"`
	Error   string `json:"error,omitempty"`
}

// String is the verdict for people.
func (v Verdict) String() string {
	switch {
	case !v.Judged:
		return "not judged"
	case v.Matches:
		return "match"
	}
	return "MISMATCH"
}

// Request is what the judge's provider receives: the system prompt (the
// prompt and the house's catalog, with aliases) and the user message (the
// rendered input).
type Request struct {
	System, User string
}

// Build makes the request for one input.
func Build(in Input, cat Catalog) Request {
	return Request{System: prompt + "\n" + cat.Text(), User: in.Render(cat)}
}

// SHA256 is the hash of the user message: the verdict recorded for an input
// is replayed only while the input is the same.
func (r Request) SHA256() string {
	h := sha256.Sum256([]byte(r.User))
	return hex.EncodeToString(h[:])
}

// Judge asks a model for verdicts.
type Judge struct {
	Model   agent.Completer
	Catalog Catalog
	// Timeout bounds one call; 0 for 90 s.
	Timeout time.Duration
}

// Ask sends one request and reads the verdict. It never fails: a provider
// error, a timeout, or an answer without a verdict is "not judged".
func (j *Judge) Ask(ctx context.Context, req Request) Verdict {
	timeout := j.Timeout
	if timeout == 0 {
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	msgs := []agent.Message{{Role: "system", Content: req.System}, {Role: "user", Content: req.User}}
	m, _, err := j.Model.Complete(ctx, msgs, []agent.ToolSpec{verdictTool})
	if err != nil {
		return Verdict{Error: err.Error()}
	}
	for _, c := range m.ToolCalls {
		if c.Name != verdictTool.Name {
			continue
		}
		var v struct {
			Matches *bool  `json:"matches"`
			Reason  string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(c.Arguments), &v); err != nil || v.Matches == nil {
			return Verdict{Error: "the verdict is not {matches, reason}"}
		}
		return Verdict{Judged: true, Matches: *v.Matches, Reason: strings.TrimSpace(v.Reason)}
	}
	return Verdict{Error: "no verdict in the answer"}
}

var (
	emailRE  = regexp.MustCompile(`[\w.+-]+@[\w-]+\.[\w.]+`)
	coordRE  = regexp.MustCompile(`-?\d{1,3}\.\d{4,}`)
	keyRE    = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{12,}|[A-Za-z0-9_-]{40,})\b`)
	sqlRE    = regexp.MustCompile(`(?is)\bselect\b.+\bfrom\b|\binsert\s+into\b|\bwhere\b.+=`)
	errBlock = errors.New("the request holds data the judge must not see")
)

// Scan lists what the user message holds that must never reach the judge's
// provider: a name of the house's places (they must be aliased), a house's
// name, an e-mail address, coordinates, a key, SQL, or any of forbidden (for
// example the answer's text). The system prompt is fixed and public.
func Scan(r Request, cat Catalog, forbidden ...string) []string {
	var out []string
	text := r.User
	for _, p := range cat.Places {
		if len(find(foldString(text), foldString(p.Name))) > 0 {
			out = append(out, "place name "+p.Name)
		}
	}
	for _, h := range []string{refset.HouseA, refset.HouseB} {
		if len(find(foldString(text), foldString(h))) > 0 {
			out = append(out, "house name "+h)
		}
	}
	for name, re := range map[string]*regexp.Regexp{"e-mail address": emailRE, "coordinates": coordRE, "key": keyRE, "SQL": sqlRE} {
		if re.MatchString(text) {
			out = append(out, name)
		}
	}
	for _, f := range forbidden {
		if f = strings.TrimSpace(f); len(f) >= 12 && strings.Contains(text, f) {
			if r := []rune(f); len(r) > 30 {
				f = string(r[:30]) + "…"
			}
			out = append(out, fmt.Sprintf("forbidden text %q", f))
		}
	}
	sort.Strings(out)
	return out
}

// ErrBlocked is the error of a request that Scan refused: it is never sent.
func ErrBlocked(findings []string) error {
	return fmt.Errorf("%w: %s", errBlock, strings.Join(findings, ", "))
}
