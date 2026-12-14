package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// openAI is any OpenAI-compatible chat completions API with tool calls.
type openAI struct {
	cfg     Config
	baseURL string
	http    *http.Client
}

func newOpenAI(c Config) (*openAI, error) {
	base := c.BaseURL
	if base == "" {
		base = "https://api.openai.com/v1"
		if c.APIKey == "" {
			return nil, fmt.Errorf("%[1]s_API_KEY is required for api.openai.com; a local server (%[1]s_BASE_URL) may need none", c.env())
		}
	}
	return &openAI{cfg: c, baseURL: base, http: &http.Client{Timeout: 180 * time.Second}}, nil
}

type oaMessage struct {
	Role       string       `json:"role"`
	Content    string       `json:"content"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
}

type oaToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (o *openAI) Complete(ctx context.Context, msgs []Message, tools []ToolSpec) (Message, Usage, error) {
	req := map[string]any{"model": o.cfg.Model, "messages": toOpenAI(msgs), "max_completion_tokens": o.cfg.maxTokens()}
	if o.cfg.Temperature != nil {
		req["temperature"] = *o.cfg.Temperature
	}
	if len(tools) > 0 {
		ts := make([]any, len(tools))
		for i, t := range tools {
			ts[i] = map[string]any{"type": "function", "function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": t.Parameters}}
		}
		req["tools"] = ts
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Message{}, Usage{}, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Message{}, Usage{}, err
	}
	hr.Header.Set("Content-Type", "application/json")
	if o.cfg.APIKey != "" {
		hr.Header.Set("Authorization", "Bearer "+o.cfg.APIKey)
	}
	resp, err := o.http.Do(hr)
	if err != nil {
		return Message{}, Usage{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return Message{}, Usage{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Message{}, Usage{}, fmt.Errorf("%s: %s: %s", o.cfg.Host(), resp.Status, strings.TrimSpace(string(b[:min(len(b), 300)])))
	}
	var out struct {
		Choices []struct {
			Message      oaMessage `json:"message"`
			FinishReason string    `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return Message{}, Usage{}, fmt.Errorf("%s: %w", o.cfg.Host(), err)
	}
	u := Usage{InputTokens: out.Usage.PromptTokens, OutputTokens: out.Usage.CompletionTokens}
	if len(out.Choices) == 0 {
		return Message{}, u, fmt.Errorf("%s: no choices", o.cfg.Host())
	}
	if r := out.Choices[0].FinishReason; r == "length" || r == "content_filter" {
		return Message{}, u, fmt.Errorf("%s: the completion stopped: %s", o.cfg.Host(), r)
	}
	m := Message{Role: "assistant", Content: out.Choices[0].Message.Content}
	for _, c := range out.Choices[0].Message.ToolCalls {
		m.ToolCalls = append(m.ToolCalls, ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: c.Function.Arguments})
	}
	return m, u, nil
}

func toOpenAI(msgs []Message) []oaMessage {
	out := make([]oaMessage, len(msgs))
	for i, m := range msgs {
		out[i] = oaMessage{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID}
		for _, c := range m.ToolCalls {
			var tc oaToolCall
			tc.ID, tc.Type = c.ID, "function"
			tc.Function.Name, tc.Function.Arguments = c.Name, c.Arguments
			out[i].ToolCalls = append(out[i].ToolCalls, tc)
		}
	}
	return out
}
