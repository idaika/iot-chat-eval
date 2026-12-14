package agent

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Completer is one model behind one provider's API. The agent's loop, its
// tool, and the evaluation are the same for every provider.
type Completer interface {
	Complete(ctx context.Context, msgs []Message, tools []ToolSpec) (Message, Usage, error)
}

// Message is one message of the conversation, in a provider-neutral form.
type Message struct {
	Role       string // system, user, assistant, or tool
	Content    string
	ToolCalls  []ToolCall // an assistant's calls
	ToolCallID string     // the call a tool message answers
	// Raw is the assistant message as its provider returned it, sent back
	// unchanged on the next request (Anthropic's thinking blocks must be).
	Raw any
}

// ToolCall is a call the model asked for; Arguments is a JSON object.
type ToolCall struct {
	ID, Name, Arguments string
}

// ToolSpec is a tool as the model sees it: Parameters is a JSON schema.
type ToolSpec struct {
	Name, Description string
	Parameters        map[string]any
}

// Usage counts the tokens of one completion.
type Usage struct {
	InputTokens, OutputTokens int
}

// Providers lists the supported providers.
var Providers = []string{"openai", "anthropic"}

// Config chooses the provider and the model. Nothing is assumed: the
// provider and the model are required.
type Config struct {
	// Provider is openai (any OpenAI-compatible chat completions API: OpenAI,
	// Ollama, vLLM, OpenRouter, ...) or anthropic (Anthropic's Messages API).
	Provider string
	Model    string
	// BaseURL is the API's address; empty for the provider's own.
	BaseURL string
	// APIKey is optional: a local server needs none, and the Anthropic client
	// also reads ANTHROPIC_API_KEY or the profile of `ant auth login`.
	APIKey string
	// Temperature is sent only when set: some models accept only their
	// default.
	Temperature *float64
	// Effort is Anthropic's output_config.effort (low … max), sent only when
	// set.
	Effort string
	// MaxTokens caps each completion; 0 for 16000.
	MaxTokens int
	// Env is the prefix of the variables the configuration was read from,
	// named in its errors: AGENT (the default) or JUDGE.
	Env string
}

// ConfigFromEnv reads AGENT_PROVIDER, AGENT_MODEL, AGENT_BASE_URL,
// AGENT_API_KEY, AGENT_TEMPERATURE, AGENT_EFFORT, and AGENT_MAX_TOKENS.
func ConfigFromEnv() (Config, error) { return ConfigFromEnvPrefix("AGENT") }

// ConfigFromEnvPrefix reads the same variables with another prefix: the
// judge's model is configured by JUDGE_PROVIDER, JUDGE_MODEL, and so on.
func ConfigFromEnvPrefix(prefix string) (Config, error) {
	c, err := ReadEnvPrefix(prefix)
	if err != nil {
		return c, err
	}
	return c, c.Validate()
}

// ReadEnvPrefix reads the variables with prefix without validating them: a
// caller that sets the model itself (the judge's list of models) validates
// afterwards.
func ReadEnvPrefix(prefix string) (Config, error) {
	env := func(name string) string { return os.Getenv(prefix + "_" + name) }
	c := Config{
		Provider: strings.ToLower(strings.TrimSpace(env("PROVIDER"))),
		Model:    strings.TrimSpace(env("MODEL")),
		BaseURL:  strings.TrimRight(strings.TrimSpace(env("BASE_URL")), "/"),
		APIKey:   env("API_KEY"),
		Effort:   strings.TrimSpace(env("EFFORT")),
		Env:      prefix,
	}
	if s := strings.TrimSpace(env("TEMPERATURE")); s != "" {
		t, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return c, fmt.Errorf("%s_TEMPERATURE: %w", prefix, err)
		}
		c.Temperature = &t
	}
	if s := strings.TrimSpace(env("MAX_TOKENS")); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return c, fmt.Errorf("%s_MAX_TOKENS: a positive integer", prefix)
		}
		c.MaxTokens = n
	}
	return c, nil
}

func (c Config) env() string {
	if c.Env == "" {
		return "AGENT"
	}
	return c.Env
}

// Validate checks the configuration; the provider and the model are required.
func (c Config) Validate() error {
	var errs []error
	e := c.env()
	if !slices.Contains(Providers, c.Provider) {
		errs = append(errs, fmt.Errorf("%s_PROVIDER: one of %s", e, strings.Join(Providers, ", ")))
	}
	if c.Model == "" {
		errs = append(errs, fmt.Errorf("%s_MODEL: the provider's model id", e))
	}
	if c.BaseURL != "" {
		if u, err := url.Parse(c.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("%s_BASE_URL: an http or https URL", e))
		}
	}
	if c.Effort != "" && c.Provider != "anthropic" {
		errs = append(errs, fmt.Errorf("%s_EFFORT: only with the anthropic provider", e))
	}
	return errors.Join(errs...)
}

// Host names where the model runs, for the run's metadata.
func (c Config) Host() string {
	if c.BaseURL == "" {
		return map[string]string{"openai": "api.openai.com", "anthropic": "api.anthropic.com"}[c.Provider]
	}
	if u, err := url.Parse(c.BaseURL); err == nil && u.Host != "" {
		return u.Host
	}
	return c.BaseURL
}

func (c Config) maxTokens() int {
	if c.MaxTokens > 0 {
		return c.MaxTokens
	}
	return 16000
}

// New returns the provider's client.
func New(c Config) (Completer, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if c.Provider == "anthropic" {
		return newAnthropic(c), nil
	}
	return newOpenAI(c)
}
