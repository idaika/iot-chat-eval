package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Nothing is assumed: without a provider and a model, nothing runs.
func TestConfigRequiresProviderAndModel(t *testing.T) {
	for name, c := range map[string]struct {
		cfg  Config
		want string
	}{
		"empty":                {Config{}, "AGENT_PROVIDER"},
		"no model":             {Config{Provider: "anthropic"}, "AGENT_MODEL"},
		"unknown provider":     {Config{Provider: "acme", Model: "m"}, "AGENT_PROVIDER"},
		"bad base URL":         {Config{Provider: "openai", Model: "m", BaseURL: "localhost:11434"}, "AGENT_BASE_URL"},
		"effort with openai":   {Config{Provider: "openai", Model: "m", BaseURL: "http://x", Effort: "low"}, "AGENT_EFFORT"},
		"openai without a key": {Config{Provider: "openai", Model: "m"}, "AGENT_API_KEY"},
	} {
		_, err := New(c.cfg)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error naming %s", name, err, c.want)
		}
	}
	for _, c := range []Config{
		{Provider: "openai", Model: "m", BaseURL: "http://localhost:11434/v1"},
		{Provider: "anthropic", Model: "m"},
	} {
		if _, err := New(c); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// A conversation with a tool call and its result, as the loop keeps it.
var exchange = []Message{
	{Role: "system", Content: "be brief"},
	{Role: "user", Content: "¿Qué temperatura hizo ayer?"},
	{Role: "assistant", ToolCalls: []ToolCall{
		{ID: "a", Name: "query_metrics", Arguments: `{"metrics":[{"metric":"temperature","aggregation":"avg"}]}`},
		{ID: "b", Name: "query_metrics", Arguments: `{"metrics":[{"metric":"humidity","aggregation":"avg"}]}`},
	}},
	{Role: "tool", ToolCallID: "a", Content: "temperature.avg 18,2 °C"},
	{Role: "tool", ToolCallID: "b", Content: "error: first_day and last_day are required"},
}

func capture(t *testing.T, reply string) (*httptest.Server, *map[string]any) {
	t.Helper()
	got := map[string]any{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Errorf("request body: %v", err)
		}
		got["_path"], got["_auth"], got["_key"] = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, reply)
	}))
	t.Cleanup(s.Close)
	return s, &got
}

func TestOpenAIClient(t *testing.T) {
	s, got := capture(t, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":"",
		"tool_calls":[{"id":"c1","type":"function","function":{"name":"query_metrics","arguments":"{\"metrics\":[]}"}}]}}],
		"usage":{"prompt_tokens":120,"completion_tokens":30}}`)
	m, err := New(Config{Provider: "openai", Model: "some-model", BaseURL: s.URL + "/v1", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	msg, u, err := m.Complete(context.Background(), exchange, tools)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Name != "query_metrics" || msg.ToolCalls[0].Arguments != `{"metrics":[]}` || u.InputTokens != 120 || u.OutputTokens != 30 {
		t.Errorf("reply: %+v %+v", msg, u)
	}
	r := *got
	if r["_path"] != "/v1/chat/completions" || r["_auth"] != "Bearer k" || r["model"] != "some-model" {
		t.Errorf("request: path %v, auth %v, model %v", r["_path"], r["_auth"], r["model"])
	}
	if _, ok := r["temperature"]; ok {
		t.Error("temperature sent though not configured")
	}
	if n := len(r["messages"].([]any)); n != len(exchange) {
		t.Errorf("%d messages, want %d", n, len(exchange))
	}
	if n := len(r["tools"].([]any)); n != len(tools) {
		t.Errorf("%d tools, want %d", n, len(tools))
	}
}

func TestAnthropicClient(t *testing.T) {
	s, got := capture(t, `{"id":"msg_1","type":"message","role":"assistant","model":"some-model",
		"content":[{"type":"text","text":"Consulto."},{"type":"tool_use","id":"tu_1","name":"query_metrics","input":{"metrics":[]}}],
		"stop_reason":"tool_use","usage":{"input_tokens":200,"output_tokens":40}}`)
	m, err := New(Config{Provider: "anthropic", Model: "some-model", BaseURL: s.URL, APIKey: "k", Effort: "low"})
	if err != nil {
		t.Fatal(err)
	}
	msg, u, err := m.Complete(context.Background(), exchange, tools)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "Consulto." || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "tu_1" || msg.ToolCalls[0].Arguments != `{"metrics":[]}` || u.InputTokens != 200 {
		t.Errorf("reply: %+v %+v", msg, u)
	}
	if msg.Raw == nil {
		t.Error("the provider's message is not kept to send back")
	}
	r := *got
	if r["_path"] != "/v1/messages" || (r["_key"] != "k" && r["_auth"] != "Bearer k") || r["model"] != "some-model" {
		t.Errorf("request: path %v, key %v, auth %v, model %v", r["_path"], r["_key"], r["_auth"], r["model"])
	}
	if oc, _ := r["output_config"].(map[string]any); oc["effort"] != "low" {
		t.Errorf("output_config: %v", r["output_config"])
	}
	if _, ok := r["temperature"]; ok {
		t.Error("temperature sent though not configured")
	}
	// The system prompt apart; user, assistant, and one user message with
	// both tool results, the refused call marked as an error.
	if sys, _ := r["system"].([]any); len(sys) != 1 {
		t.Errorf("system: %v", r["system"])
	}
	msgs := r["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("%d messages, want 3: %v", len(msgs), msgs)
	}
	last := msgs[2].(map[string]any)["content"].([]any)
	if len(last) != 2 || last[1].(map[string]any)["is_error"] != true || last[0].(map[string]any)["tool_use_id"] != "a" {
		t.Errorf("tool results: %v", last)
	}
	tl := r["tools"].([]any)
	if len(tl) != len(tools) || tl[0].(map[string]any)["input_schema"].(map[string]any)["required"] == nil {
		t.Errorf("tools: %v", tl)
	}

	// The next request sends the assistant message back as it came.
	next := append(append([]Message(nil), exchange[:2]...), msg)
	if _, _, err := m.Complete(context.Background(), next, tools); err != nil {
		t.Fatal(err)
	}
	back := (*got)["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if len(back) != 2 || back[1].(map[string]any)["id"] != "tu_1" {
		t.Errorf("assistant message sent back: %v", back)
	}
}

func TestAnthropicRefusalIsAnError(t *testing.T) {
	s, _ := capture(t, `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],
		"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber"},"usage":{"input_tokens":1,"output_tokens":0}}`)
	m, _ := New(Config{Provider: "anthropic", Model: "m", BaseURL: s.URL, APIKey: "k"})
	if _, _, err := m.Complete(context.Background(), exchange[:2], tools); err == nil || !strings.Contains(err.Error(), "declined") {
		t.Errorf("refusal: %v", err)
	}
}

// The judge's model is configured like the agent's, with its own prefix.
func TestConfigFromEnvPrefix(t *testing.T) {
	t.Setenv("JUDGE_PROVIDER", "Anthropic")
	t.Setenv("JUDGE_MODEL", "")
	t.Setenv("JUDGE_TEMPERATURE", "0")
	c, err := ConfigFromEnvPrefix("JUDGE")
	if err == nil || !strings.Contains(err.Error(), "JUDGE_MODEL") || strings.Contains(err.Error(), "AGENT_") {
		t.Errorf("error %v", err)
	}
	if c.Provider != "anthropic" || c.Temperature == nil || *c.Temperature != 0 {
		t.Errorf("config %+v", c)
	}
	t.Setenv("JUDGE_MODEL", "m")
	if _, err := ConfigFromEnvPrefix("JUDGE"); err != nil {
		t.Error(err)
	}
}
