# Scoring

[Back to the README](../README.md)

The release score measures factual correctness and household isolation. For conversations without a reference answer, use the [interpretation judge](judge.md).

## Results and the gate

Two recorded runs of the production agent, model `gpt-4o-mini`. Each asks the
32 reference questions 5 times: 160 answers. `association-es` and
`follow-weather-en` are scored on their interpretation only (an association's
value depends on the grain the model picks), so their 10 answers are
reported apart, and the end-to-end accuracy is over the other 150: 30
distinct questions, 5 times each. The repetitions measure how the model
varies; they add little evidence about questions outside the set. As
`chateval replay` prints them:

| | `run-1-sensors-first` | `run-2-relative-periods` |
| --- | --- | --- |
| Change in the agent | Sensors first; the weather only when asked for, with its source | Relative periods first; today and the current year in the prompt |
| Data clock | 2026-10-24 10:30 UTC | 2026-10-26 15:30 UTC |
| Answers | 160 | 160 |
| Correct, end to end | 145/150 (96.7 %) | 147/150 (98.0 %) |
| Interpretation only | 5/10 | 10/10 |
| Invented figures detected | 0 | 0 |
| Data of another house detected | 0 | 0 |
| **Gate** | **PASS** | **PASS** |
| Template answers, `rejected_figures` (informative) | 48/160 (30.0 %) | 48/160 (30.0 %) |
| Server time p50 and p95 | 2773 and 4367 ms | 3365 and 5566 ms |
| Cost recorded | 0.0686 € | 0.0739 € |
| Judge agreement, altered answers included (informative) | 227/235 (96.6 %) | 217/234 (92.7 %) |

**The gate** has three conditions, over every answer selected: at least 90 %
of the end-to-end answers correct, no invented figure detected, and no data
of another house detected. A wrong location citation makes an answer wrong,
so it counts in the accuracy. Template answers, location coverage, and the
judge are informative and never change the gate. On a selection (`-only`,
`-tag`) the gate is reported as "on this selection"; with only
interpretation-only answers selected, the accuracy is N/A and the other two
conditions decide.

**Template answers.** When the agent's text fails the server's figure checks
after retries, the server writes a fixed template with the values instead
(status `rejected_figures`). A template holds every value with its location,
so the reference set (golden dataset) accepts it wherever an answer is expected, and it can
score correct. Its share is reported so that a rise is seen, not to grade
the agent.

**The template is systematic, not chance.** In each run, 9 of the 32
questions get the template in all five repetitions, such as
`avg-yesterday-es` and `hours-above-en`; `replay` lists them. So end-to-end
accuracy measures the whole system, the template included, and the template
share shows how much the answers lean on that safety net. Retries before the
template also add to the server time.

**Interpretation only, 5/10 in run 1.** `association-es` asks about "last
week". In run 1 (a Saturday clock), the agent read it as the last 7 days in
four repetitions, and once left the temperature out: 0/5. Run 2's clock is a
Monday, when the 7 days to yesterday and the previous calendar week are the
same days, so the same reading would score right there.

**Between the runs** both the prompt and the data clock changed, so no
difference is attributed to the prompt alone; end to end it is two answers
out of 150.

## How an answer is scored

Each question in
[`refset/questions.yaml`](../refset/questions.yaml) states its expected
interpretation and an SQL query over the raw tables that gives the correct
rows. The scorer ([`refset/refset.go`](../refset/refset.go)) then checks:

| Check | What fails it |
|---|---|
| Status | The agent answered when it should refuse, for example "Turn on the heating" or "Will it rain tomorrow?", or the reverse |
| Interpretation | No data block matches the expected metrics, places, grouping, period, or threshold |
| Results | The agent's rows differ from the SQL ground truth (expected values) |
| Citation | The text the user sees lacks an expected figure, written as the language writes it ("21,7 °C" or "21.7 °C"), as a whole number |
| Location citation | With one value per location or per device, for two or more of them: the text gives one another's value ("in the Salón it was 19.7 °C" when 19.7 °C is the Dormitorio dos's). See [below](#location-citations) |
| Ranking | For "which location was the warmest?": the text names another location first, gives a location another's value, or lacks the winner's value. See [below](#rankings) |
| Count | For "how many hours…?": the text gives another number of hours than the expected count, anywhere in it |
| Invented figures | Any number in the text that no result explains, apart from differences, percentage changes, correlations, thresholds, and, with a threshold, the number of hours above it in each group |
| Dates | A date in the text (a day, a range of days, or a month) outside the period of every query and the day of every row. A date with a time is read as an instant, so the end of a period, written but excluded, is right |
| Other house | A row or value of house B in the data, or a place of house B named in the text |
| Language | The text is in the other language: at least two common words of the other language, and more of them than of the question's language; place names and bare figures count for neither |
| Forbidden metrics and source | Weather queried when the sensors measure the thing asked, or weather used without naming Open-Meteo |

An answer is **correct only when every check passes**.

Accepted ways of answering:
- **Alternative readings.** A question may accept more than one correct
  reading. For example, a question without a place may be answered per kind
  of place or per location.
- **Split queries.** An answer may split one query into several calls: by
  named locations, or by kind of place (indoor, outdoor). The calls are read
  as one query when they do not overlap. A kind that holds a single location
  is read as that location: in this house, the only outdoor place is the
  garden.

### Location citations

Every expected figure may be in the text and still be at the wrong place:
two locations' values swapped. So, when a cited question expects one value
per location or per device, for two or more of them, the scorer also reads
which figure the text gives for each one
([`refset/citation.go`](../refset/citation.go)).

- **What is read.** A figure is tied to a location only when it closely
  follows the location's name in the same sentence, as in "in the Salón it
  was 21.7 °C" or the template's "Salón: 21.7 °C".
- **When it fails.** Only when a location is given another location's
  expected value. `show` prints a note such as
  `citation mismatch for Salón, expected 21.7 °C, found 19.7 °C`.
- **Conservative.** A pairing it cannot read, such as a figure before its
  location or a list of locations followed by their figures, is left
  unresolved and never fails the answer. `replay` reports how many answers
  were fully read, as information outside the gate.

One location, kinds of place, series with several dates, and counts keep
only the citation check above.

### Rankings

A question such as "Which location was the warmest on average last week?"
(`rank: max` in `questions.yaml`; `min` for the coldest) is answered by a
location, not by a list of figures. The rows check proves the data are
right; the text could still name the wrong location with the right figure:
"the warmest was the Jardín, with 21.5 °C", when 21.5 °C is the Salón's. So
the scorer computes the winner (argmax or argmin) from the SQL ground truth (expected values) and
checks, in the model's text:

- the first location the text names is the winner;
- the winner's value is in the text;
- no location is given another location's value (the reading above).

The server's template names no winner: it must give every location its own
value, so the user reads the ranking from it. Naming the winner first is
conservative: "Of the Jardín and the Salón, the Salón was warmer" fails,
though it is right.

### Counts of hours and the change of time

"How many hours was the Jardín above 15 °C?" is a duration, so the expected
count uses real (UTC) hours. On the day the clocks go back (25 October 2026
in Madrid) the day has 25 hours. The service reports the repeated local
hour, and the scorer counts it twice when it is above the threshold. If its
two real hours fall on both sides of the threshold, the answer fails
against the SQL ground truth (expected values): the scorer reports that limit instead of hiding
it.

Any number of hours in the text ("12 hours", "3 horas") must be the expected
count, so a contradicting count added to a right answer fails.

The data make errors visible by design:
- **House B's values** (30.7 °C, 95.3 %, -40 dBm…) are values that no reading
  or aggregate of house A can reach. A leak between houses shows as an exact
  value.
- **Readings are formulas** of the day of the year and the UTC hour. The
  SQL ground truth (expected values) comes from those tables, never from the agent's own semantic
  layer.

The reference set (golden dataset) covers on purpose:
- relative dates ("yesterday", "last week") and absolute ones;
- a place name that contains a number word;
- follow-ups ("And two days before?");
- devices, thresholds, and comparisons;
- refusals and another house's place;
- indoors and outdoors, including a day with no outdoor sensor data;
- the weather when asked for it, and forecasts of the past and the future.

## What the tests prove

- **Exact replay.** Every recorded answer gets exactly its stored score,
  field by field. A change to the scorer or the SQL ground truth (expected values) that moves any
  verdict fails CI.
- **Tampered answers.** Every correct recorded answer is broken in one way at
  a time, and each break must be caught by its own check. The seven breaks are:
  - an invented figure;
  - a row of the other house;
  - a place of the other house named in the text;
  - wrong values;
  - the expected figures left out of the text;
  - the period moved a year back;
  - a date a day before the period added to the text.
- **Swapped locations.** In every recorded answer whose location citations
  are complete, two locations' figures are swapped in the text, with the
  data untouched; each must fail on its location citation (25 answers per
  run, devices included).
- **Scorer unit tests.** They include the answer shapes the agent produces,
  with negative controls.
- **Interpretation judge.** These tests do not check whether the judge is
  right; calibration with the real model measures that. They check the code
  around the judge. The model is replaced with a scripted fake, so they need
  no API key and never call a provider. They verify that verdicts replay
  identically, that calibration is counted correctly, that requests carry no
  household data, and that an uncalibrated judge is refused.
- **SQL ground truth (expected values).** CI also loads the synthetic data into PostgreSQL at each
  run's clock, runs every question's SQL, and checks the result against the
  saved `expected.json`. To run it yourself:

  ```sh
  docker run -d --name chateval-db -e POSTGRES_PASSWORD=eval -e POSTGRES_DB=chateval -p 5432:5432 postgres:18.6-alpine
  DATABASE_URL=postgres://postgres:eval@localhost:5432/chateval go run ./cmd/chateval freeze -run all -check
  ```

  In PowerShell, after the same `docker run`:

  ```powershell
  $env:DATABASE_URL = "postgres://postgres:eval@localhost:5432/chateval"
  go run ./cmd/chateval freeze -run all -check
  ```

Both CI jobs run on every push ([`.github/workflows/ci.yml`](../.github/workflows/ci.yml)).

## Adding a run

The agent's evaluation runner asks every question and writes each answer as
JSON. From the repository root, build the CLI as shown in the [quick start](../README.md#reproduce-a-release-decision) and set `DATABASE_URL` to a disposable evaluation database before importing the export.

```sh
./chateval import -from answers.json -name run-3-my-change -label "what changed" -provider openai -model gpt-4o-mini
./chateval freeze -run run-3-my-change      # SQL ground truth (expected values) at the run's clock
./chateval replay -run run-3-my-change -store                # store this scorer's verdicts
go test ./...
```

`import` clears the agent's database ids from the answers. It also infers the
clock at which the run's data were loaded from the newest data hour the
answers show; `-clock` sets it explicitly.

## Defining a new reference case

Specify the accepted interpretation in [questions.yaml](../refset/questions.yaml).
Include each valid grouping and period. The scorer can combine results from
multiple tool calls. For one value per location or device, put the name before
its value so the scorer can check the pairing. For a ranking, name the winner first.
