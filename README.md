# iot-chat-eval

[In 30 seconds](#how-it-works-in-30-seconds) · [Quick start](#reproduce-a-release-decision) · [Chat architecture](#how-the-chatbot-answers) · [Datasets](#which-dataset-is-used-when) · [LLM as a Judge](#llm-as-a-judge) · [Commands](#commands) · [MIT license](LICENSE)

iot-chat-eval is the **evaluation framework used in production to validate the AI assistant in IoT_B**, a private home monitoring product. It checks every prompt, model or provider change against the same bilingual dataset and flags potential misunderstandings in real conversations.

**Recorded result** · [Run 2](runs/run-2-relative-periods/) passed with **147/150 correct answers (98.0%)**, zero invented figures and zero cross-household leaks detected.

- **Can we release this change?** A deterministic evaluator compares the production agent’s answers with the **reference set (golden dataset)** and its SQL ground truth (expected values). It checks which data the agent requested, which rows it received and what the user read.
- **Did the assistant understand the user?** Real conversations have no predefined answer. iot-chat-eval uses [LLM as a Judge](#llm-as-a-judge) to check whether the assistant’s queries match the user’s intent.

You can reproduce both the release decision and the judge’s calibration **offline**. The repository works with two agents, and the same evaluator scores both:

| | Production agent | Reference agent |
| --- | --- | --- |
| Included in this repository | No, only its [recorded runs](runs/), made with synthetic households and readings | Yes, see [reference agent](docs/reference-agent.md) |
| How it queries data | Two LLM stages over a semantic layer | A single tool, `query_metrics`, that validates the request before running SQL |
| How it writes answers | Drafts with placeholders that the server fills | Writes the answer directly, without placeholders |
| Use it for | The results shown in this README | Live experiments with a provider of your choice. Its results do not reproduce the production results |

## How it works in 30 seconds

**Before a release · the evaluator, against the reference set (golden dataset)**

1. Ask the chatbot the 32 questions of the reference set (golden dataset), in English and Spanish, five times each to measure consistency.
2. For each answer, a deterministic evaluator (no LLM involved) checks two things against the reference set (golden dataset): did the chatbot understand the question, and did it give the right figures?
3. The change can be released if at least 90% of answers are correct, with no invented figures and no cross-household data leaks.

**In production · the LLM judge, on real conversations**

4. Real conversations have no expected answer. A separate LLM judge, first calibrated against the reference set (golden dataset), flags possible misunderstandings for human review. It never affects the release decision.

## Reproduce a release decision

Use [Go 1.27+](https://go.dev/dl/) from the repository root. The first build downloads dependencies. The recorded examples need neither API keys nor PostgreSQL.

```sh
git clone https://github.com/idaika/iot-chat-eval.git
cd iot-chat-eval
go test ./...
go build -o chateval ./cmd/chateval
./chateval replay -run run-2-relative-periods
./chateval show -run run-2-relative-periods -id avg-yesterday-es -n 1 -v
./chateval calibrate -run run-2-relative-periods -check
```

On Windows, build with `go build -o chateval.exe ./cmd/chateval` and run `.\chateval.exe` instead of `./chateval`.

With Docker, run `docker run --rm -v "${PWD}:/src" -w /src golang:1.27 go run ./cmd/chateval replay -run run-2-relative-periods` after cloning.

### Where the numbers come from

Each run asks the 32 questions five times, so it records **160 answers** (32 × 5).

- **150 count towards the release gate** (30 questions × 5). They are scored end to end: interpretation, rows and final answer.
- **10 are scored on their interpretation only** (2 questions × 5). These questions compare two series, such as temperature against humidity. Their values depend on the grain the model picks, so there is no single correct figure.
- **234 judge calibration cases** in run 2: the 160 recorded interpretations plus 74 copies altered on purpose, with a changed period, metric or place. Run 1 has 75 altered copies, so its calibration uses **235**.

| What to look for | Recorded result | What it measures |
| --- | --- | --- |
| Release gate | **PASS** · 147/150 (98.0%) | Correct end-to-end answers. All three [release criteria](#release-criteria-and-judge-calibration) met |
| Template answers (`rejected_figures`) | 48/160 (30.0%) | Answers where the server rejected the model’s draft and sent its template with the verified values instead. Informative: the final answer is scored like any other and can still be correct |
| Interpretation-only cases | 10/10 | Whether the agent selected the expected queries for two additional questions |
| Judge calibration | 217/234 (92.7%) | Agreement with the evaluator on 160 recorded and 74 deliberately altered cases |

[Compare both recorded runs, latency and cost](docs/scoring.md#results-and-the-gate).

## How the chatbot answers

The production assistant uses **two LLM stages**. All access to household data goes through a **semantic layer**. The chat does not use text-to-SQL. The model describes what it needs using a controlled vocabulary of metrics, aggregations, places and time periods. The server owns SQL generation and household access.

> What was the average temperature inside the house yesterday?

### Stage 1 · The LLM interprets the question

The model turns the question into a structured request. In the [recorded run](runs/run-2-relative-periods/answers.json), the clock is set to 26 October 2026 in Madrid. “Inside” selects indoor sensors and “yesterday” covers the previous local day. Here are the relevant fields from the interpretation.

```json
{
  "metrics": [{"metric": "temperature", "aggregation": "avg"}],
  "location_kinds": ["indoor"],
  "group_by": ["location_kind"],
  "period": {
    "start": "2026-10-25T00:00",
    "end": "2026-10-26T00:00",
    "time_zone": "Europe/Madrid",
    "grain": "day"
  }
}
```

### Between stages · The server queries the data

The server validates the request against the semantic layer and resolves the authorised household from the authenticated user. The model cannot select another household. The server translates the validated request into SQL and executes it. For this question, the query returns **20.712 °C**.

### Stage 2 · The LLM drafts the answer

The model writes a sentence with placeholders for measurements (`{v1}`) and, where needed, periods (`{p1}`). The server validates the draft and fills the placeholders from the query results and period metadata.

| Step | Text |
| --- | --- |
| Illustrative draft | `The average temperature inside the house yesterday was {v1}.` |
| Recorded answer | The average temperature inside the house yesterday was 20.7 °C. |

If the draft still fails validation after retries, the server renders a template with the verified values. Both paths produce a final answer that the evaluator can score.

The CLI shows the template path as `status rejected_figures`. The status describes the model’s **draft**, which was rejected. The score describes the **final answer** the user reads. So `CORRECT, status rejected_figures` is not a contradiction: the draft was discarded and the template answer was right.

### How iot-chat-eval checks both stages

The evaluator compares the **interpretation** with the reference set (golden dataset), the **returned rows** and the **final answer** with the SQL ground truth (expected values). The evaluator computes it with its own SQL, separately from the chat’s data access path.


```mermaid
flowchart TB
    Q["Question"] --> I["LLM stage 1<br/>Interpret the question"]
    I -->|Structured request| M["Semantic layer<br/>Validate request and apply household scope"]
    M --> D["Server<br/>Build and execute SQL"]
    D -->|Rows| T["LLM stage 2<br/>Draft with placeholders"]
    T --> A["Server<br/>Insert verified values or use a template"]
    I -->|Interpretation| S{"Evaluator<br/>deterministic scorer"}
    D -->|rows| S
    A -->|Final answer| S
    X["Reference set (golden dataset)<br/>Expected interpretation and<br/>SQL ground truth (expected values)"] --> S
    S --> G1["≥ 90% end-to-end accuracy"]
    S --> G2["0 invented figures"]
    S --> G3["0 cross-household leaks"]
    G1 & G2 & G3 --> R{"Release gate<br/>PASS if all three hold"}
```

Inspect this example offline with the CLI built in the [quick start](#reproduce-a-release-decision).

```sh
./chateval show -run run-2-relative-periods -id inside-en -n 1 -v
```

## How the evaluator checks location labels

> ¿Cuál fue la temperatura media de cada ubicación ayer?
>
> What was the average temperature at each location yesterday?

This is [`avg-yesterday-es`](refset/questions.yaml), the case opened by `show` in the quick start. The run’s clock is set to 26 October 2026 in Madrid.

1. **Interpretation.** The agent selects average temperature, grouped by location, for the local day of 25 October.
2. **SQL ground truth (expected values).** The question’s SQL calculates each average directly from the synthetic readings. The [saved SQL ground truth (expected values)](runs/run-2-relative-periods/expected.json) includes 21.744 °C for Salón and 11.576 °C for Jardín.
3. **Answer.** The [recorded response](runs/run-2-relative-periods/answers.json) shows Salón at 21.7 °C, Jardín at 11.6 °C and Dormitorio dos at 19.7 °C.
4. **Evaluation.** The scorer checks the interpretation, rows and displayed values against the reference. Swapping Salón and Jardín would leave all three numbers intact and still fail the location check.

The CLI prints `CORRECT, status rejected_figures` here: the server discarded the model’s draft and sent its template, and that answer matches the reference ([see Stage 2](#stage-2--the-llm-drafts-the-answer)).

## Which dataset is used when?

A dataset is a collection of cases used for a specific check. The reference set (golden dataset) holds the 32 questions and their expected behaviour. The **SQL ground truth (expected values)** is the set of correct figures for each question: a SQL query written by hand for that question (the `expected` field) computes them directly from the synthetic fixtures, without going through the chatbot, and `freeze` saves them in each recorded run. A run records what a particular version of the agent actually did.

| Data | Contents | Use |
| --- | --- | --- |
| [Reference set (golden dataset)](refset/questions.yaml) | 32 English and Spanish questions, context, accepted interpretations, expected refusals and, where applicable, the SQL that computes the SQL ground truth (expected values) | Define correct behaviour before testing a change |
| [Synthetic fixtures](groundtruth/fixtures.sql) | Readings, devices and locations for separate households | Run the SQL at a fixed time and check household isolation |
| [Recorded runs](runs/) | Run metadata, agent responses, SQL ground truth (expected values) and judge verdicts | Replay scores offline and compare versions |
| [Calibration cases](docs/judge.md#calibration) | Recorded interpretations plus copies with a changed period, metric or place | Test whether the judge recognises both correct and incorrect interpretations |
| [Conversations](conversations/questions.yaml) | Synthetic user-style exchanges and follow-ups with no expected answer | Reproduce the production review workflow on unlabelled questions |

## Release criteria and judge calibration

**The evaluator** uses deterministic checks. A run passes when at least **90%** of end-to-end answers are correct, with **zero** invented figures and **zero** cross-household leaks detected.

- **Invented figures.** Any number in the answer that no query result explains.
- **Household isolation.** The server enforces it: the model cannot select another household. The evaluator verifies it with a second synthetic household whose values house A can never produce, so any leak shows up as an exact match.

[CI](.github/workflows/ci.yml) replays every run, tests deliberately modified answers and recomputes the SQL ground truth (expected values) in PostgreSQL to check the saved copy.

**The calibrator** tests the judge. It compares the judge’s verdict with the evaluator’s interpretation check, using the expected status for refusals. At least **90% agreement** is required by default. Approval applies to a specific provider, model, temperature, prompt and input format. Changing any of these requires recalibration.

## LLM as a Judge

A separate language model checks whether the queries chosen by the assistant capture the user’s intent. It receives the question, earlier questions, local date and the assistant’s interpretation. Readings, the final answer and the SQL ground truth (expected values) stay outside the judge’s input. Place names are replaced by aliases such as “location 2 (indoor)”. Every request is scanned before it is sent, and it is blocked if it contains a place or house name, the answer’s text, an email address, coordinates, a key or SQL. No household details reach the judge’s provider.

> What’s the temperature in the living room right now?
>
> And in the garden?

| Query chosen for the follow-up | Illustrative verdict | Reason |
| --- | --- | --- |
| Latest garden temperature | `matches: true` | The query keeps the metric and time and changes the location. |
| Yesterday’s average garden temperature | `matches: false` | The user changed only the location and still wants the current temperature. |

The judge returns a verdict and a short reason in English. Once [calibrated](#release-criteria-and-judge-calibration), its flags and local checks for place, period and language help prioritise human review.

[See the conversation and calibration diagrams](docs/how-it-works.md) · [Inspect the calibration record](judge/calibrations/13240676a7195fee.json)

### Choosing the judge model

You can name one judge model yourself with `JUDGE_MODEL`, or let the calibrator choose: list models in `JUDGE_MODELS`, cheapest first, and it keeps the first one that passes calibration on both recorded runs. A candidate is dropped as soon as it can no longer pass, and a request cap limits the total cost. [Escalation diagram, configuration and limits](docs/judge.md#choosing-the-model-by-hand-or-automatically).

## Commands

Run these from the repository root after building the CLI. Replace `NAME`, `ID`, `A` and `B` with run names or case IDs. Use `./chateval <command> -h` for flags.

| Command | Purpose | Requires |
| --- | --- | --- |
| `./chateval list` | Browse reference questions and tags. | Local files |
| `./chateval replay [-run NAME]` | Recompute scores and the gate. Defaults to the newest run. Exit code 3 means the gate failed or a stored score changed. | Recorded run |
| `./chateval show -id ID -n 1 -v` | Inspect the expected interpretation, rows and actual answer for one repetition. | Recorded run |
| `./chateval compare -a A -b B` | Identify improvements and regressions by question. | Two runs |
| `./chateval import -from answers.json -name NAME` | Import a production evaluation run. | Exported responses |
| `./chateval freeze -run NAME` | Compute and save the SQL ground truth (expected values) at the run’s clock. | PostgreSQL |
| `./chateval ask "question"` | Ask the reference agent live. A free question checks invented figures and household isolation. | PostgreSQL, agent provider |
| `./chateval run -name NAME` | Record a new reference-agent run, five repetitions per question by default. | PostgreSQL, agent provider |
| `./chateval judge -run NAME` | Read saved verdicts or request live verdicts on recorded and altered interpretations. | Saved verdicts or judge provider |
| `./chateval calibrate -run NAME` | Save agreement and approval. Add `-check` to verify the existing record without writing. | Saved verdicts |
| `./chateval calibrate -escalate -run A -confirm B` | Try models in cost order until one passes both runs. | Judge provider, `JUDGE_MODELS` |
| `./chateval conversations record` | Record new synthetic conversations. | PostgreSQL, agent provider |
| `./chateval conversations rate -id ID -down` | Mark an exchange for review. | Recorded conversation |
| `./chateval conversations judge -thumbs-down` | Review selected exchanges with an approved judge. | Calibrated judge, provider |
| `./chateval conversations list -flagged` | List cases flagged by the judge or local checks, with reasons. | Recorded conversations |

Use `-only 'avg-*'` or `-tag weather` with `list`, `replay` and `compare`. A filtered replay applies the gate only to that selection.

For live commands, point `DATABASE_URL` at a **disposable** PostgreSQL database named `chateval` or `iot_eval`. The tool loads synthetic data there. Configure the [reference agent](docs/reference-agent.md) with `AGENT_*` and the [judge](docs/judge.md) with `JUDGE_*`.

## Documentation

| Guide | What you can do |
| --- | --- |
| [Evaluation workflow](docs/how-it-works.md) | Follow the scoring and conversation review diagrams. |
| [Scoring and results](docs/scoring.md) | Compare runs, inspect tests and [import a production run](docs/scoring.md#adding-a-run). |
| [LLM as a Judge](docs/judge.md) | Calibrate a judge, select a model and review flagged conversations. |
| [Reference agent](docs/reference-agent.md) | Connect a provider and run live experiments. |
| [Repository layout](docs/repository.md#layout) | Find the implementation and recorded evidence. |
