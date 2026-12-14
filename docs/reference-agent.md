# Reference agent

[Back to the README](../README.md)

Use the [reference agent](../agent) to try a model or provider on synthetic household data.
The [production assistant](../README.md#how-the-chatbot-answers) routes data access through its private semantic layer. The public agent implements a smaller interface for experiments.
Its single tool, `query_metrics`, validates the metrics, locations, period, grain and
threshold before running SQL for house A. Its answers use the same format as the
[production runs](../runs), so the same evaluator can score them.

Results from `ask` and `run` describe the public reference agent. To reproduce
the production agent’s results, use `./chateval replay` with a recorded run.

## Choose a provider

| Provider | `AGENT_PROVIDER` | Covers |
|---|---|---|
| OpenAI-compatible | `openai` | OpenAI, and any server with the same chat completions API: Ollama, vLLM, OpenRouter, … (set `AGENT_BASE_URL`) |
| Anthropic | `anthropic` | Anthropic's Messages API, through the official Go SDK |

| Variable | |
|---|---|
| `AGENT_PROVIDER` | required: `openai` or `anthropic` |
| `AGENT_MODEL` | required: the provider's model id |
| `AGENT_BASE_URL` | the API's address; empty for the provider's own |
| `AGENT_API_KEY` | the key; a local server needs none. With `anthropic`, without it, the SDK reads `ANTHROPIC_API_KEY` or the profile of `ant auth login` |
| `AGENT_TEMPERATURE` | sent only when set (some models accept only their default) |
| `AGENT_EFFORT` | `anthropic` only: `low` … `max`, sent only when set |
| `AGENT_MAX_TOKENS` | the cap per completion; 16000 when unset |

With `anthropic` you need no key: sign in once with
[`ant auth login`](https://github.com/anthropics/anthropic-cli) (a browser
sign-in to your Claude Console account), and leave `AGENT_API_KEY` unset. The
SDK finds the profile `ant` stores in `~/.config/anthropic` (on Windows,
`%APPDATA%\Anthropic`). In Docker, pass a short-lived token from the profile
instead: `-e ANTHROPIC_AUTH_TOKEN="$(ant auth print-credentials --access-token)"`.
A mounted profile folder is refused when its file permissions are open, as
on Windows.

The key or the sign-in is only read from your machine. CI never calls a model:
it tests both clients against a local fake server.

```sh
# A disposable PostgreSQL for the synthetic data
docker run -d --name chateval-db -p 5432:5432 -e POSTGRES_PASSWORD=eval -e POSTGRES_DB=chateval postgres:18.6-alpine
export DATABASE_URL=postgres://postgres:eval@localhost:5432/chateval

export AGENT_PROVIDER=anthropic AGENT_MODEL=claude-sonnet-4-5  # example, choose an available model
# export AGENT_PROVIDER=openai AGENT_MODEL=gpt-4o-mini  # set AGENT_API_KEY separately
# export AGENT_PROVIDER=openai AGENT_MODEL=llama3.2 AGENT_BASE_URL=http://localhost:11434/v1   # Ollama

go run ./cmd/chateval ask "What was the average temperature outside yesterday?"   # a free question
go run ./cmd/chateval ask -only no-place-es                             # a question from the reference set (golden dataset), with its verdict
go run ./cmd/chateval ask -tag weather                                  # a block
go run ./cmd/chateval run -name my-run -n 5                             # the whole set, recorded under runs/my-run
```

In PowerShell on Windows, set the variables this way. The `docker` and
`go run` commands are the same.

```powershell
$env:DATABASE_URL = "postgres://postgres:eval@localhost:5432/chateval"

$env:AGENT_PROVIDER = "anthropic"; $env:AGENT_MODEL = "claude-sonnet-4-5"  # example, choose an available model
# $env:AGENT_PROVIDER = "openai"; $env:AGENT_MODEL = "gpt-4o-mini"  # set AGENT_API_KEY separately
# $env:AGENT_PROVIDER = "openai"; $env:AGENT_MODEL = "llama3.2"; $env:AGENT_BASE_URL = "http://localhost:11434/v1"   # Ollama
```

- **A free question** is scored on the checks that need no expected answer:
  invented figures and data of the other house.
- **A question from the reference set (golden dataset)** gets the full verdict. Its SQL ground truth (expected values) is
  computed by SQL at the same clock as the data.
- **`run`** writes `meta.json`, `answers.json`, and `expected.json`, as for the
  recorded runs. Then `replay`, `show`, and `compare` work on it. Each run
  starts at the current time, so it has its own SQL ground truth (expected values).

Follow-ups keep the conversation: `ask -before "What was the average temperature
inside the house yesterday?" "And outside?"`.

[`agent/agent_test.go`](../agent/agent_test.go) checks the tool against the
SQL ground truth (expected values) with a scripted model, without network. For the questions it
covers, the calls a correct model makes score correct, and wrong calls score
wrong. Examples of wrong calls: the wrong day, no daily grain, or the weather
instead of the sensors. A place of the other house is refused.
[`agent/llm_test.go`](../agent/llm_test.go) checks what each client sends and
reads, against a local fake server.

Each run records its provider and model in `meta.json`. A refusal by the
model stops the run with an error: no fallback to another model, so a run
is always answered by the model it names.
