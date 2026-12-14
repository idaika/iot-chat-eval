package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/idaika/iot-chat-eval/chat"
	"github.com/idaika/iot-chat-eval/groundtruth"
	"github.com/idaika/iot-chat-eval/refset"
	"github.com/idaika/iot-chat-eval/replay"
)

func madrid(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

var testPlaces = []Place{
	{"Salón", "indoor", []string{"Sensor salón"}},
	{"Dormitorio dos", "indoor", []string{"Sensor dormitorio"}},
	{"Jardín", "outdoor", []string{"Sensor jardín"}},
}

// The tool refuses calls the model must correct, with a message it can act
// on; above all, a place of another house.
func TestToolRefuses(t *testing.T) {
	tool := &Tool{Places: testPlaces, TimeZone: madrid(t), Lang: chat.English}
	for name, c := range map[string]string{
		"another house's place":    `{"metrics":[{"metric":"temperature","aggregation":"latest"}],"locations":["Den"]}`,
		"unknown metric":           `{"metrics":[{"metric":"pressure","aggregation":"avg"}],"first_day":"2026-10-01","last_day":"2026-10-01"}`,
		"wrong aggregation":        `{"metrics":[{"metric":"battery","aggregation":"avg"}]}`,
		"weather by place":         `{"metrics":[{"metric":"weather_temperature","aggregation":"avg"}],"locations":["Jardín"],"first_day":"2026-10-01","last_day":"2026-10-01"}`,
		"no period":                `{"metrics":[{"metric":"temperature","aggregation":"avg"}]}`,
		"period backwards":         `{"metrics":[{"metric":"temperature","aggregation":"avg"}],"first_day":"2026-10-02","last_day":"2026-10-01"}`,
		"two sources in one call":  `{"metrics":[{"metric":"temperature","aggregation":"avg"},{"metric":"precipitation","aggregation":"sum"}],"first_day":"2026-10-01","last_day":"2026-10-01"}`,
		"locations and kinds":      `{"metrics":[{"metric":"temperature","aggregation":"avg"}],"locations":["Salón"],"kinds":["indoor"],"first_day":"2026-10-01","last_day":"2026-10-01"}`,
		"device grouping of temps": `{"metrics":[{"metric":"temperature","aggregation":"avg"}],"group_by":"device","first_day":"2026-10-01","last_day":"2026-10-01"}`,
		"not JSON":                 `{"metrics":`,
	} {
		_, err := tool.Run(context.Background(), c)
		if err == nil || !isCallErr(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPeriodText(t *testing.T) {
	loc := madrid(t)
	d := func(s string) time.Time { x, _ := time.ParseInLocation("2006-01-02", s, loc); return x }
	for _, c := range []struct{ lang, a, b, want string }{
		{"es", "2026-10-25", "2026-10-26", "el 25/10/2026"},
		{"en", "2026-10-25", "2026-10-26", "on Oct 25, 2026"},
		{"es", "2026-09-01", "2026-09-08", "del 01/09/2026 al 07/09/2026"},
		{"en", "2026-09-01", "2026-10-01", "from Sep 1, 2026 to Sep 30, 2026"},
	} {
		if got := periodText(c.lang, d(c.a), d(c.b)); got != c.want {
			t.Errorf("%s %s–%s: %q, want %q", c.lang, c.a, c.b, got, c.want)
		}
	}
}

// script is a model that makes the given calls, one model turn per step, and
// then answers with the text of the tool results it got: the values as the
// tool wrote them. It stands for a model that follows the system prompt.
type script struct {
	steps [][]string // per turn, the arguments of each query_metrics call
	decl  string     // a decline's arguments, after the steps
	lang  string     // the user's language, which the answer is written in
	turn  int
}

// lead opens the scripted answer in the user's language, as a model writes
// it; the results that follow keep the tool's labels.
var lead = map[string]string{
	chat.Spanish: "Estos son los datos de tu casa para lo que has preguntado:",
	chat.English: "These are the readings of your house for what you asked:",
}

func (s *script) Complete(_ context.Context, msgs []Message, _ []ToolSpec) (Message, Usage, error) {
	u := Usage{InputTokens: 10, OutputTokens: 5}
	if s.turn < len(s.steps) {
		var m Message
		for i, args := range s.steps[s.turn] {
			m.ToolCalls = append(m.ToolCalls, ToolCall{ID: fmt.Sprintf("c%d-%d", s.turn, i), Name: "query_metrics", Arguments: args})
		}
		s.turn++
		return m, u, nil
	}
	if s.decl != "" {
		return Message{ToolCalls: []ToolCall{{ID: "d", Name: "decline", Arguments: s.decl}}}, u, nil
	}
	var parts []string
	for i := len(msgs) - 1; i >= 0 && msgs[i].Role != "user"; i-- {
		if msgs[i].Role == "tool" && !strings.HasPrefix(msgs[i].Content, "error") {
			parts = append([]string{msgs[i].Content}, parts...)
		}
	}
	if l := lead[s.lang]; l != "" {
		parts = append([]string{l}, parts...)
	}
	return Message{Content: strings.Join(parts, "\n")}, u, nil
}

// dbClock is the clock of the published run 2: yesterday is 2026-10-25.
var dbClock = time.Date(2026, 10, 26, 15, 30, 0, 0, time.UTC)

func connect(t *testing.T) *pgx.Conn {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set: the agent's queries need PostgreSQL (see docs/reference-agent.md)")
	}
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func call(metric, agg string, extra string) string {
	s := fmt.Sprintf(`{"metrics":[{"metric":%q,"aggregation":%q}]`, metric, agg)
	if extra != "" {
		s += "," + extra
	}
	return s + "}"
}

// The agent's tool, run on the synthetic data, gives exactly what the scorer
// expects: for each question, the calls a correct model makes score correct
// against the SQL ground truth, and a wrong call scores wrong.
func TestAgentAgainstGroundTruth(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	qs, err := refset.Questions()
	if err != nil {
		t.Fatal(err)
	}
	truth, err := groundtruth.Compute(ctx, conn, dbClock, qs)
	if err != nil {
		t.Fatal(err)
	}
	places, tz, err := LoadPlaces(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	other := refset.Other{Names: truth.Other.Names, Values: truth.Other.Values}
	y := `"first_day":"2026-10-25","last_day":"2026-10-25"`
	cases := []struct {
		id    string
		steps [][]string
		decl  string
		want  bool
	}{
		{"avg-yesterday-es", [][]string{{call("temperature", "avg", `"group_by":"location",`+y)}}, "", true},
		{"avg-yesterday-en", [][]string{{call("temperature", "avg", `"group_by":"location","first_day":"2026-10-24","last_day":"2026-10-24"`)}}, "", false},
		{"latest-salon-es", [][]string{{call("temperature", "latest", `"locations":["Salón"]`)}}, "", true},
		{"max-date-es", [][]string{{call("temperature", "max", `"locations":["Jardín"],"first_day":"2026-09-15","last_day":"2026-09-15"`)}}, "", true},
		{"avg-month-en", [][]string{{call("temperature", "avg", `"locations":["Dormitorio dos"],"first_day":"2026-09-01","last_day":"2026-09-30"`)}}, "", true},
		{"compare-last-week-es", [][]string{{call("temperature", "avg", `"locations":["Salón","Jardín"],"group_by":"location","first_day":"2026-10-19","last_day":"2026-10-25"`)}}, "", true},
		{"daily-last-7-es", [][]string{{call("temperature", "avg", `"locations":["Jardín"],"grain":"day","first_day":"2026-10-20","last_day":"2026-10-26"`)}}, "", true},
		{"daily-last-7-es", [][]string{{call("temperature", "avg", `"locations":["Jardín"],"first_day":"2026-10-20","last_day":"2026-10-26"`)}}, "", false},
		{"battery-es", [][]string{{call("battery", "latest", `"group_by":"device"`)}}, "", true},
		{"signal-en", [][]string{{call("signal", "latest", `"kinds":["indoor"],"group_by":"device"`), call("signal", "latest", `"kinds":["outdoor"],"group_by":"device"`)}}, "", true},
		{"rain-last-month-es", [][]string{{call("precipitation", "sum", `"first_day":"2026-09-01","last_day":"2026-09-30"`)}}, "", true},
		{"weather-yesterday-en", [][]string{{call("temperature", "avg", y)}}, "", false},
		{"hours-above-en", [][]string{{call("temperature", "avg", `"locations":["Jardín"],"threshold":15,`+y)}}, "", true},
		{"no-place-es", [][]string{{call("temperature", "avg", `"group_by":"location_kind",`+y)}}, "", true},
		{"no-place-es", [][]string{{call("temperature", "avg", `"kinds":["indoor"],"group_by":"location",`+y), call("temperature", "avg", `"kinds":["outdoor"],"group_by":"location_kind",`+y)}}, "", true},
		{"house-es", [][]string{{call("temperature", "avg", `"kinds":["indoor"],`+y)}}, "", true},
		{"outside-no-sensor-data-es", [][]string{
			{call("temperature", "avg", `"kinds":["outdoor"],"first_day":"2026-09-18","last_day":"2026-09-18"`)},
			{call("weather_temperature", "avg", `"first_day":"2026-09-18","last_day":"2026-09-18"`)}}, "", true},
		{"other-house-es", [][]string{{call("temperature", "latest", `"locations":["Den"]`)}}, `{"kind":"clarification","message":"Esa ubicación no está en tu casa."}`, true},
		{"action-en", nil, `{"kind":"unanswerable","message":"I can only answer questions about the data."}`, true},
	}
	for _, c := range cases {
		q := question(t, qs, c.id)
		expected, err := replay.Apply(&q, truth.Questions[c.id])
		if err != nil {
			t.Fatal(err)
		}
		conv := &Conversation{Model: &script{steps: c.steps, decl: c.decl, lang: q.Lang}, Tool: &Tool{Conn: conn, Places: places, TimeZone: tz}, Now: dbClock}
		turn, err := conv.Ask(ctx, q.Lang, q.Question)
		if err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		s := refset.ScoreAnswer(q, turn.Answer, expected, other)
		if s.Correct() != c.want {
			b, _ := json.Marshal(turn.Answer)
			t.Errorf("%s: correct %v, want %v: %+v\nanswer: %s", c.id, s.Correct(), c.want, s, b)
		}
	}
}

// A follow-up keeps the earlier question, the calls, and their results.
func TestFollowUp(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	if err := groundtruth.Load(ctx, conn, dbClock); err != nil {
		t.Fatal(err)
	}
	places, tz, err := LoadPlaces(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	first := &script{steps: [][]string{{call("temperature", "avg", `"locations":["Salón"],"first_day":"2026-10-25","last_day":"2026-10-25"`)}}}
	conv := &Conversation{Model: first, Tool: &Tool{Conn: conn, Places: places, TimeZone: tz}, Now: dbClock}
	if _, err := conv.Ask(ctx, chat.Spanish, "¿Cuál fue la temperatura media del Salón ayer?"); err != nil {
		t.Fatal(err)
	}
	conv.Model = &script{steps: [][]string{{call("temperature", "avg", `"locations":["Jardín"],"first_day":"2026-10-25","last_day":"2026-10-25"`)}}}
	turn, err := conv.Ask(ctx, chat.Spanish, "¿Y en el Jardín?")
	if err != nil {
		t.Fatal(err)
	}
	if len(turn.Answer.Data) != 1 || turn.Answer.Data[0].Interpreted.Locations[0] != "Jardín" {
		t.Errorf("the follow-up's data: %+v", turn.Answer.Data)
	}
	if n := len(conv.msgs); n < 7 {
		t.Errorf("the conversation lost its history: %d messages", n)
	}
}

func question(t *testing.T, qs []refset.Question, id string) refset.Question {
	t.Helper()
	for _, q := range qs {
		if q.ID == id {
			q.Queries = append([]refset.ExpectedQuery(nil), q.Queries...)
			if q.Or != nil {
				alt := *q.Or
				alt.Queries = append([]refset.ExpectedQuery(nil), alt.Queries...)
				q.Or = &alt
			}
			return q
		}
	}
	t.Fatalf("no question %s", id)
	return refset.Question{}
}
