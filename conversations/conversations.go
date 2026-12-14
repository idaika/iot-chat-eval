// Package conversations simulates the real use of the chat: questions as
// users would write them, with no expected answer, the answers the reference
// agent gave, and a 👎 where a user would mark one. Nothing in it is a real
// conversation: the questions are synthetic and the answers come from the
// synthetic houses.
//
// On these conversations only the interpretation judge (package judge) and
// the local checks (Checks) can say something, as on IoT_B's review page.
package conversations

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/judge"
)

// Default paths, from the repository's root.
const (
	QuestionsFile = "conversations/questions.yaml"
	LogFile       = "conversations/log.json"
	JudgedFile    = "conversations/judged.json"
)

// Question is one entry of questions.yaml. Questions of the same
// conversation are asked in their order, in one conversation of the agent.
type Question struct {
	ID           string `yaml:"id"`
	Conversation string `yaml:"conversation"`
	Lang         string `yaml:"lang"`
	Question     string `yaml:"question"`
}

// LoadQuestions reads questions.yaml.
func LoadQuestions(path string) ([]Question, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var qs []Question
	if err := yaml.Unmarshal(b, &qs); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	seen := map[string]bool{}
	for i, q := range qs {
		if q.ID == "" || seen[q.ID] || q.Conversation == "" || (q.Lang != chat.Spanish && q.Lang != chat.English) || q.Question == "" {
			return nil, fmt.Errorf("%s: question %d (%q): needs a unique id, a conversation, lang es or en, and a question", path, i+1, q.ID)
		}
		seen[q.ID] = true
	}
	return qs, nil
}

// Conversations groups questions by conversation, in the file's order.
func Conversations(qs []Question) [][]Question {
	var out [][]Question
	at := map[string]int{}
	for _, q := range qs {
		i, ok := at[q.Conversation]
		if !ok {
			i = len(out)
			at[q.Conversation] = i
			out = append(out, nil)
		}
		out[i] = append(out[i], q)
	}
	return out
}

// Ratings of an exchange, as a user gives them.
const (
	ThumbsDown = -1
	NoRating   = 0
	ThumbsUp   = 1
)

// Exchange is one question and the chat's answer, as IoT_B keeps it: what
// the review page shows. It holds no rows.
type Exchange struct {
	ID           string                `json:"id"`
	Conversation string                `json:"conversation"`
	AskedAt      string                `json:"asked_at"` // RFC 3339, UTC
	TimeZone     string                `json:"time_zone"`
	Lang         string                `json:"lang"`
	Before       []string              `json:"before,omitempty"`
	Question     string                `json:"question"`
	Status       string                `json:"status"`
	Interpreted  []chat.Interpretation `json:"interpreted"`
	Text         string                `json:"text"`
	Rating       int                   `json:"rating"`
}

// Local is when the question was asked, in the house's time zone.
func (e Exchange) Local() (time.Time, error) {
	t, err := time.Parse(time.RFC3339, e.AskedAt)
	if err != nil {
		return t, fmt.Errorf("exchange %s: asked_at: %w", e.ID, err)
	}
	loc, err := time.LoadLocation(e.TimeZone)
	if err != nil {
		return t, fmt.Errorf("exchange %s: time_zone: %w", e.ID, err)
	}
	return t.In(loc), nil
}

// Input is what the judge sees of the exchange.
func (e Exchange) Input() (judge.Input, error) {
	t, err := e.Local()
	if err != nil {
		return judge.Input{}, err
	}
	return judge.Input{AskedAt: t, Lang: e.Lang, Before: e.Before, Question: e.Question, Status: e.Status, Queries: e.Interpreted}, nil
}

// Log is log.json: the recorded conversations.
type Log struct {
	// Agent names the model that answered: provider (host) and model.
	Agent     string     `json:"agent"`
	Exchanges []Exchange `json:"exchanges"`
}

// LoadLog reads log.json.
func LoadLog(path string) (*Log, error) {
	var l Log
	if err := readJSON(path, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// Find returns the exchange with id.
func (l *Log) Find(id string) *Exchange {
	for i := range l.Exchanges {
		if l.Exchanges[i].ID == id {
			return &l.Exchanges[i]
		}
	}
	return nil
}

// Recorded reports whether every question of the conversation is in the
// log, and whether some is.
func (l *Log) Recorded(conv []Question) (all, some bool) {
	n := 0
	for _, q := range conv {
		if l.Find(q.ID) != nil {
			n++
		}
	}
	return n == len(conv), n > 0
}

// Judged is judged.json: the judge's verdicts on exchanges, each with the
// fingerprint of the judge that gave it.
type Judged struct {
	Judges   map[string]judge.Fingerprint `json:"judges"`
	Verdicts map[string]ExchangeVerdict   `json:"verdicts"`
}

// ExchangeVerdict is the judge's verdict on one exchange.
type ExchangeVerdict struct {
	Judge   string        `json:"judge"` // the fingerprint's id
	Input   string        `json:"input_sha256"`
	Date    string        `json:"date"`
	Verdict judge.Verdict `json:"verdict"`
}

// LoadJudged reads judged.json; a missing file is no verdict yet.
func LoadJudged(path string) (*Judged, error) {
	j := &Judged{Judges: map[string]judge.Fingerprint{}, Verdicts: map[string]ExchangeVerdict{}}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return j, nil
	}
	if err := readJSON(path, j); err != nil {
		return nil, err
	}
	if j.Judges == nil {
		j.Judges = map[string]judge.Fingerprint{}
	}
	if j.Verdicts == nil {
		j.Verdicts = map[string]ExchangeVerdict{}
	}
	return j, nil
}

// JudgedBy reports whether the judge fp gave a verdict on the exchange's
// current input.
func (j *Judged) JudgedBy(id, input, fp string) bool {
	v, ok := j.Verdicts[id]
	return ok && v.Judge == fp && v.Input == input && v.Verdict.Judged
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// IDs are the log's ids, in order.
func (l *Log) IDs() []string {
	var out []string
	for _, e := range l.Exchanges {
		out = append(out, e.ID)
	}
	return out
}
