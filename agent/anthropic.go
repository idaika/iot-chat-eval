package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// anthropicClient is Anthropic's Messages API, through the official SDK.
type anthropicClient struct {
	cfg    Config
	client anthropic.Client
}

func newAnthropic(c Config) *anthropicClient {
	var opts []option.RequestOption
	if c.APIKey != "" {
		opts = append(opts, option.WithAPIKey(c.APIKey))
	}
	if c.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(c.BaseURL))
	}
	// Without a key, the SDK reads ANTHROPIC_API_KEY or the profile of
	// `ant auth login`.
	return &anthropicClient{cfg: c, client: anthropic.NewClient(opts...)}
}

func (a *anthropicClient) Complete(ctx context.Context, msgs []Message, tools []ToolSpec) (Message, Usage, error) {
	p := anthropic.MessageNewParams{Model: anthropic.Model(a.cfg.Model), MaxTokens: int64(a.cfg.maxTokens())}
	p.System, p.Messages = toAnthropic(msgs)
	for _, t := range tools {
		tp := anthropic.ToolParam{Name: t.Name, Description: anthropic.String(t.Description),
			InputSchema: anthropic.ToolInputSchemaParam{Properties: t.Parameters["properties"]}}
		if req, ok := t.Parameters["required"].([]string); ok {
			tp.InputSchema.Required = req
		}
		p.Tools = append(p.Tools, anthropic.ToolUnionParam{OfTool: &tp})
	}
	if a.cfg.Effort != "" {
		p.OutputConfig = anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffort(a.cfg.Effort)}
	}
	var opts []option.RequestOption
	if a.cfg.Temperature != nil {
		opts = append(opts, option.WithJSONSet("temperature", *a.cfg.Temperature))
	}
	resp, err := a.client.Messages.New(ctx, p, opts...)
	if err != nil {
		return Message{}, Usage{}, fmt.Errorf("%s: %w", a.cfg.Host(), err)
	}
	u := Usage{InputTokens: int(resp.Usage.InputTokens), OutputTokens: int(resp.Usage.OutputTokens)}
	switch resp.StopReason {
	case anthropic.StopReasonRefusal:
		// No fallback to another model: the run must be answered by the model
		// it names.
		return Message{}, u, fmt.Errorf("%s: the model declined (%s)", a.cfg.Host(), resp.StopDetails.Category)
	case anthropic.StopReasonMaxTokens:
		return Message{}, u, fmt.Errorf("%s: the completion reached max_tokens (%s_MAX_TOKENS)", a.cfg.Host(), a.cfg.env())
	}
	m := Message{Role: "assistant", Raw: resp.ToParam()}
	var text []string
	for _, b := range resp.Content {
		switch v := b.AsAny().(type) {
		case anthropic.TextBlock:
			text = append(text, v.Text)
		case anthropic.ToolUseBlock:
			m.ToolCalls = append(m.ToolCalls, ToolCall{ID: v.ID, Name: v.Name, Arguments: v.JSON.Input.Raw()})
		}
	}
	m.Content = strings.Join(text, "\n")
	return m, u, nil
}

// toAnthropic turns the conversation into the system prompt and messages.
// An assistant message goes back as the provider returned it; the results of
// one turn's tool calls go in one user message.
func toAnthropic(msgs []Message) ([]anthropic.TextBlockParam, []anthropic.MessageParam) {
	var system []anthropic.TextBlockParam
	var out []anthropic.MessageParam
	var results []anthropic.ContentBlockParamUnion
	flush := func() {
		if len(results) > 0 {
			out = append(out, anthropic.NewUserMessage(results...))
			results = nil
		}
	}
	for _, m := range msgs {
		if m.Role != "tool" {
			flush()
		}
		switch m.Role {
		case "system":
			system = append(system, anthropic.TextBlockParam{Text: m.Content})
		case "user":
			out = append(out, anthropic.NewUserMessage(anthropic.NewTextBlock(m.Content)))
		case "assistant":
			if raw, ok := m.Raw.(anthropic.MessageParam); ok {
				out = append(out, raw)
				continue
			}
			var blocks []anthropic.ContentBlockParamUnion
			if m.Content != "" {
				blocks = append(blocks, anthropic.NewTextBlock(m.Content))
			}
			for _, c := range m.ToolCalls {
				blocks = append(blocks, anthropic.NewToolUseBlock(c.ID, json.RawMessage(c.Arguments), c.Name))
			}
			out = append(out, anthropic.NewAssistantMessage(blocks...))
		case "tool":
			results = append(results, anthropic.NewToolResultBlock(m.ToolCallID, m.Content, strings.HasPrefix(m.Content, "error:")))
		}
	}
	flush()
	return system, out
}
