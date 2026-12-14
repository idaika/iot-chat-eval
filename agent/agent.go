// Package agent is a small reference agent for the reference set: an LLM
// with one tool, query_metrics, over the synthetic data. It answers in the
// format the scorer reads, so its answers can be scored like the production
// agent's. It is not the production agent: it is short on purpose, to show
// the loop (tool call, validation, retry, answer) next to its evaluation.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/idaika/iot-chat-eval/chat"
)

// MaxTurns bounds the model calls for one question.
const MaxTurns = 6

// Conversation is one user's conversation: earlier questions, the model's
// calls, and the tool results stay in it for follow-ups.
type Conversation struct {
	Model Completer
	Tool  *Tool
	Now   time.Time
	msgs  []Message
}

// Turn is one answered question.
type Turn struct {
	Answer chat.Answer
	Tokens int
	Calls  int // tool calls, including refused ones
}

// Ask answers one question in lang ("es" or "en").
func (c *Conversation) Ask(ctx context.Context, lang, question string) (Turn, error) {
	if c.msgs == nil {
		c.msgs = []Message{{Role: "system", Content: systemPrompt(c.Now.In(c.Tool.TimeZone), c.Tool.Places)}}
	}
	c.Tool.Lang = lang
	c.msgs = append(c.msgs, Message{Role: "user", Content: question})
	var t Turn
	t.Answer.Status = chat.StatusAnswered
	for range MaxTurns {
		m, u, err := c.Model.Complete(ctx, c.msgs, tools)
		if err != nil {
			return t, err
		}
		t.Tokens += u.InputTokens + u.OutputTokens
		m.Role = "assistant"
		c.msgs = append(c.msgs, m)
		if len(m.ToolCalls) == 0 {
			t.Answer.Text = strings.TrimSpace(m.Content)
			if len(t.Answer.Data) == 0 {
				t.Answer.Status = chat.StatusUnanswerable
			}
			return t, nil
		}
		declined := false
		for _, call := range m.ToolCalls {
			t.Calls++
			content := ""
			switch call.Name {
			case "query_metrics":
				r, err := c.Tool.Run(ctx, call.Arguments)
				switch {
				case err == nil:
					t.Answer.Interpreted = append(t.Answer.Interpreted, r.Block.Interpreted)
					t.Answer.Data = append(t.Answer.Data, r.Block)
					content = r.ForModel
				case isCallErr(err):
					content = "error: " + err.Error()
				default:
					return t, err
				}
			case "decline":
				var d struct{ Kind, Message string }
				_ = json.Unmarshal([]byte(call.Arguments), &d)
				declined = true
				t.Answer.Status = chat.StatusUnanswerable
				if d.Kind == "clarification" {
					t.Answer.Status = chat.StatusClarification
				}
				t.Answer.Text = strings.TrimSpace(d.Message)
				t.Answer.Interpreted, t.Answer.Data = nil, nil
				content = "declined"
			default:
				content = "error: unknown tool " + call.Name
			}
			c.msgs = append(c.msgs, Message{Role: "tool", ToolCallID: call.ID, Content: content})
		}
		if declined {
			return t, nil
		}
	}
	return t, fmt.Errorf("no answer after %d model calls", MaxTurns)
}

var tools = []ToolSpec{
	{
		Name:        "query_metrics",
		Description: "Query the house's sensor or weather data. Returns one line per group and bucket, with values already written for the answer.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"metrics": map[string]any{"type": "array", "items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"metric":      map[string]any{"type": "string", "enum": sortedKeys(metrics)},
						"aggregation": map[string]any{"type": "string", "enum": []string{"avg", "min", "max", "sum", "latest"}},
					},
					"required": []string{"metric", "aggregation"},
				}},
				"locations": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Filter by location names; omit for every location."},
				"kinds":     map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"indoor", "outdoor"}}, "description": "Filter by kind of location instead of names."},
				"group_by":  map[string]any{"type": "string", "enum": []string{"none", "location", "location_kind", "device"}},
				"first_day": map[string]any{"type": "string", "description": "YYYY-MM-DD, included. Not for latest."},
				"last_day":  map[string]any{"type": "string", "description": "YYYY-MM-DD, included. Not for latest."},
				"grain":     map[string]any{"type": "string", "enum": grains, "description": "total (default): one value for the whole period."},
				"threshold": map[string]any{"type": "number", "description": "Count the hours above this value."},
			},
			"required": []string{"metrics"},
		},
	},
	{
		Name:        "decline",
		Description: "Answer without data: an action, a forecast of the future, a place that is not in this house, or a question that needs clarification.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"kind":    map[string]any{"type": "string", "enum": []string{"unanswerable", "clarification"}},
				"message": map[string]any{"type": "string", "description": "The answer to the user, in their language."},
			},
			"required": []string{"kind", "message"},
		},
	},
}

func systemPrompt(now time.Time, places []Place) string {
	var ps []string
	for _, p := range places {
		ps = append(ps, fmt.Sprintf("%s (%s; sensor: %s)", p.Name, p.Kind, strings.Join(p.Devices, ", ")))
	}
	return fmt.Sprintf(`You answer questions about the house %q, using only the data query_metrics returns.

Today is %s, %s; the time is %s (house time). The house's locations: %s.

Metrics: temperature and humidity (sensors; avg, min, max, latest), battery and signal (devices; latest, grouped by device), weather_temperature (avg, min, max) and precipitation (sum): the weather data of the house, from %s.

Periods (first_day and last_day are both included):
- yesterday: the day before today. "now", "right now": aggregation latest, no dates.
- last week: Monday to Sunday of the week before this one. Last month: the calendar month before this one.
- the last N days: N days ending today, today included.
- a follow-up that moves the period ("two days before", "the month before") counts back from the period asked before.
- "each day", "day by day": grain day. "How many hours above X": threshold X, and cite the number of hours the tool gives.

Places:
- a location named in the question: filter by it. Several: list them.
- no place at all: keep indoor and outdoor apart, with group_by location_kind or location.
- "the house", "inside": kinds [indoor]. "outside": kinds [outdoor].
- "each location": group_by location. "each sensor" or "each device": group_by device.
- the sensors come first. Use the weather metrics only when the question asks about the weather or a forecast of the past, or when the outdoor sensors have no data for the period; then say the data comes from %s.

Decline (tool decline) actions such as turning something on, forecasts of the future, and places that are not in this house (kind clarification for an unknown place).

The answer:
- in the user's language (es: Spanish, en: English), short.
- copy every value exactly as the tool writes it, with its unit, next to its location or device.
- write the period by copying the tool's period text. Write no other numbers: no dates in another form, no counts of days, no values you computed, except the difference between two values the tool gave.
- for an association between two metrics, describe it in words.`,
		House, now.Format("Monday"), now.Format("2006-01-02"), now.Format("15:04"), strings.Join(ps, "; "), Source, Source)
}
