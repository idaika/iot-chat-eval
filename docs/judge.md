# LLM as a Judge in iot-chat-eval

[Back to the README](../README.md)

The [production assistant](../README.md#how-the-chatbot-answers) uses two LLM stages.
The first selects metrics, places, grouping and periods through a semantic layer.
The server validates this interpretation, applies household permissions and runs
the SQL. The second stage drafts text with placeholders. The server inserts
the verified values. The judge reviews the first stage’s interpretation.

The scorer checks the final answer without a model: invented figures,
cited values and their locations, dates, the other house, the language. On the reference set (golden dataset) it also
checks the interpretation, by comparing it with the expected one. On real
conversations there is no expected interpretation. A misread question gives
a coherent answer to the wrong question, and nothing catches it unless the
user marks a 👎.

The interpretation judge is a model for that one gap.

Before it is used, it is calibrated on the reference set (golden dataset). With a list of models,
the cheapest that passes is chosen automatically:

```mermaid
flowchart LR
    G["Reference set (golden dataset)<br/>Recorded and altered cases"] --> E
    M["Models to try<br/>cheapest first"] --> E{"Calibration on<br/>run 1"}
    E -- "too many mistakes:<br/>stopped early" --> N["Next model"]
    N -- "candidate available" --> E
    N -- "list exhausted" --> X["No judge approved"]
    E -- "≥ 90 %" --> C{"Confirmation<br/>on run 2"}
    C -- "fails" --> N
    C -- "≥ 90 %" --> P["Judge recorded<br/>with its fingerprint"]
    P --> U["Used on real conversations:<br/>flags misunderstood questions"]
```

**What it sees.** Only what is needed to judge the reading:
- when the question was asked (house time), with the calendar of that day:
  yesterday, last week, last month, the last 7 days, already resolved, so
  that it never counts days;
- the earlier questions of the conversation;
- the question;
- the queries the first call chose, or that it declined; a latest value is
  shown without the period and grain the chat keeps for it.

Places are replaced by aliases ("location 2 (indoor)") in the question and
in the queries. It never sees the expected interpretation, the rows, the
figures, the answer's text, or SQL. Every request is scanned before it is
sent, and a request with a place name, a house name, the answer's text, an
e-mail address, coordinates, a key, or SQL is blocked.

**Why only the interpretation.** Everything else already has a check
without a model. A judge of the text would grade what the scorer measures
exactly. The judge follows the same interpretation rules as the chat.

**It is advisory.** It never changes a score, the gate, or an exit code of
`replay`. A provider error or a timeout leaves that answer "not judged".

## Calibration

Before it is used on conversations, the judge is calibrated on the reference
set, where the truth is known:

```sh
unset JUDGE_MODELS
export JUDGE_PROVIDER=openai JUDGE_MODEL=gpt-4.1  # set JUDGE_API_KEY separately
go run ./cmd/chateval judge -run run-1-sensors-first      # live: verdicts recorded in runs/<run>/judge.json
go run ./cmd/chateval calibrate -run run-1-sensors-first  # the judge's verdicts against the scorer's
```

In PowerShell, set the variables this way; the `go run` commands are the same:

```powershell
Remove-Item Env:JUDGE_MODELS -ErrorAction SilentlyContinue
$env:JUDGE_PROVIDER = "openai"; $env:JUDGE_MODEL = "gpt-4.1"  # set JUDGE_API_KEY separately
```

- **The labels.** The judge's verdict is compared with the scorer's
  `Interpretation`. For a question the chat must decline ("Turn on the
  heating"), the label is its status, because declining is the right
  reading there.
- **Altered interpretations.** Recorded interpretations are mostly right: a
  judge that always says "matches" would nearly pass on them alone. So the
  first repetition of each question is also altered on purpose, in three
  ways:
  - the period moved back by its own length;
  - a metric swapped for a neighbour;
  - another place.

  Each altered answer is scored again. Its label is the scorer's verdict,
  never assumed wrong.
- **The result.** `calibrate` prints:
  - every disagreement, with both verdicts and the judge's reason;
  - the agreement, overall and on the recorded and altered answers apart,
    and on distinct interpretations, where five identical repetitions count
    once;
  - the count of each direction: the judge accepts what the scorer fails,
    or rejects what it passes. A case not judged counts as a disagreement.
  - pass or fail against `-threshold` (90 % by default), on the agreement
    over every answer.
- **The record.** The calibration is written to
  `judge/calibrations/<fingerprint>.json` and committed, so it is public,
  with its result on each run. A failed one is recorded too: it cannot be
  used, and it is not paid for again.

### What the agreement means

- **It grades the judge, not the chatbot.** Agreement is how often the
  judge gives the scorer's verdict on the interpretation. The chatbot's
  accuracy is the scorer's share of correct answers, over every check; the
  judge never changes it, nor the gate.
- **It is about the interpretation only.** The judge sees the question, with
  its dates and thresholds, but no query result and not the answer's text,
  so its agreement says nothing about the figures or the text.
- **The threshold is configurable.** `-threshold` sets it; 90 % is the
  default.
- **Run 2 confirms; it does not validate independently.** Both runs ask the
  same 32 questions, so a judge confirmed on run 2 has been tested twice on
  the same questions, with other answers and another data clock. A set of
  questions kept apart for validation is future work.
- **The overall figure hides the direction.** The judge on record,
  `gpt-4.1` at temperature 0, as `calibrate -check` prints it:

  | | `run-1-sensors-first` | `run-2-relative-periods` |
  | --- | --- | --- |
  | Agreement, every answer | 227/235 (96.6 %) | 217/234 (92.7 %) |
  | Recorded answers | 154/160 (96.2 %) | 145/160 (90.6 %) |
  | Altered answers | 73/75 (97.3 %) | 72/74 (97.3 %) |
  | Distinct interpretations | 109/114 (95.6 %) | 105/111 (94.6 %) |
  | Judge accepts what the scorer fails | 3 | 2 |
  | Judge rejects what the scorer passes | 5 | 15 |
  | Recall: misreadings the judge rejects | 81/84 (96.4 %) | 71/73 (97.3 %) |
  | Precision: its rejections the scorer fails too | 81/86 (94.2 %) | 71/86 (82.6 %) |

  On conversations the judge's job is to flag a misread question, so recall
  and precision say more than the agreement: it misses few misreadings, and
  in run 2 about one flag in six is a reading the scorer accepts. 10 of
  those 15 rejections are `house-es` and `inside-en`, readings by kind of
  place that the reference set (golden dataset) accepts. The runs differ in the
  agent's prompt and in the data clock, so the difference is not attributed
  to the prompt alone.

`judge` without `JUDGE_*` replays the recorded verdicts, as `replay` does
with answers. CI runs `calibrate -check` on every run with a `judge.json`:
the verdicts must give the result its committed record holds for that run.

**Fingerprint.** A calibration holds only for the judge it examined:
provider, endpoint, model, temperature or effort, the hash of the prompt
and its verdict tool, and the version of the input's format (a test pins
what the judge is shown to it). Set `JUDGE_TEMPERATURE=0` where the model
allows it: at the provider's default, one judge may pass on one try and fail
on the next. Another model or prompt is another judge, which must
pass its own calibration. Inputs are judged once: repetitions with the same
interpretation are one request.

The recorded calibrations, passed and failed, are in
[`judge/calibrations/`](../judge/calibrations).

## Choosing the model: by hand or automatically

**By hand** (the default), `JUDGE_MODEL` names one model. You run `judge`
and `calibrate` with it, as above, and try another model yourself if it
fails.

**Automatically**, `JUDGE_MODELS` lists models of one provider, cheapest
first. One command finds the cheapest that passes:

```sh
unset JUDGE_MODEL
export JUDGE_PROVIDER=openai JUDGE_MODELS=gpt-4o-mini,gpt-4.1  # set JUDGE_API_KEY separately
go run ./cmd/chateval calibrate -escalate -run run-1-sensors-first -confirm run-2-relative-periods
```

In PowerShell:

```powershell
Remove-Item Env:JUDGE_MODEL -ErrorAction SilentlyContinue
$env:JUDGE_PROVIDER = "openai"; $env:JUDGE_MODELS = "gpt-4o-mini,gpt-4.1"  # set JUDGE_API_KEY separately
```

This command can incur provider charges and saves new verdicts in the run
directories.

Each model is examined in order; the first that passes is the judge.
- **Stopped early.** At 90 % on 235 interpretations, a judge may disagree
  at most 23 times. A model that goes past that is stopped there: the
  requests left would not change its result. For example, after 24
  disagreements the best possible result is 211/235 (89.8 %), so no more
  requests are sent to that model.
- **Confirmed on a second run.** Calibrating several models on one run and
  keeping the first that passes favours a lucky pass. The model must also
  pass `-confirm`, a run it has not been chosen on.
- **A cap on spending.** `-max-requests` (500 by default) is never exceeded,
  over all the models. A model stopped by the cap is not recorded; run again
  with a larger cap to go on.
- **Unavailable is not failed.** A model whose provider fails 3 requests in
  a row (a model that does not exist, a wrong key, no quota) is reported
  with the provider's error and not recorded; the next model is examined.
- **Nothing paid twice.** A model with a calibration of this fingerprint is
  not asked again: a passed one ends the escalation, a failed one is
  skipped. A change of the prompt is a new fingerprint for every model,
  and the escalation starts again from the cheapest.

`conversations judge` then uses the cheapest model of `JUDGE_MODELS` with a
passed calibration of the current prompt, and refuses if there is none.

Each run's `judge.json` holds the verdicts of the last model examined on
it. Commit it with `judge/calibrations/`. Each examined model's verdicts are
also kept in `runs/<run>/judge.<fingerprint>.json`, to review why a model
failed; those copies are not committed.

| Variable | |
|---|---|
| `JUDGE_PROVIDER` | required to judge live: as `AGENT_PROVIDER` |
| `JUDGE_MODEL` | by hand: the one model |
| `JUDGE_MODELS` | automatically: models cheapest first, comma separated; not with `JUDGE_MODEL` |
| `JUDGE_BASE_URL`, `JUDGE_API_KEY`, `JUDGE_TEMPERATURE`, `JUDGE_EFFORT`, `JUDGE_MAX_TOKENS` | as for the reference agent, for every model |

## Reviewing conversations without a reference answer

[`conversations/questions.yaml`](../conversations/questions.yaml) contains synthetic
questions, including short follow-ups, missing accents and unfamiliar place names.
These cases have no predefined answer. iot-chat-eval runs local checks on every
exchange and uses the calibrated judge to review selected interpretations.

```sh
go run ./cmd/chateval conversations record                  # asks the reference agent the conversations not in log.json yet
go run ./cmd/chateval conversations rate -id c04-warmest-yesterday -down   # a 👎
go run ./cmd/chateval conversations judge -thumbs-down      # the judge on 👎 exchanges (or -unjudged, -only ids)
go run ./cmd/chateval conversations list -flagged           # what the judge or a local check flags
```

- **`record`** asks each conversation once, live (`DATABASE_URL` and
  `AGENT_*`). It saves question, interpretation, status, and text in
  `conversations/log.json`, which is committed: from then on everything
  works on what is recorded, without a key.
- **`judge`** refuses, before any call, unless the configured judge's
  fingerprint has a passed calibration (with `JUDGE_MODELS`, the cheapest
  model that has one is used). If `questions.yaml` or the catalog
  of places and metrics changed after the calibration, it warns but runs.
  A change of the agent's own model needs no new calibration. Verdicts go
  to `conversations/judged.json` with the judge's fingerprint.
- **The local checks** need no model:
  - **place**: a place of the house the question names is in no query;
  - **period**: a period word ("yesterday", "last week", "the last 7 days")
    is not the period of any query;
  - **language**: the answer is in the other language.

## Review rules

For an outdoor question, the judge accepts weather as a fallback alongside
a query for the outdoor sensors. Local checks use full place names and common
period words such as “yesterday”. Reviewers can inspect the reason behind
each flag with `./chateval conversations list -flagged`.
