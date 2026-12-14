# How the evaluator works

How the evaluator scores the chatbot against the reference set (golden dataset), and how the
LLM judge reviews real conversations. The chatbot's two stages are
explained in the [README](../README.md#how-the-chatbot-answers).

## The reference set (golden dataset) and the scorer

The **reference set (golden dataset)**, [`refset/questions.yaml`](../refset/questions.yaml), holds
32 questions in English and Spanish. Each one has its expected
interpretation and the SQL query that gives its SQL ground truth (expected values), the correct rows on synthetic
data.

| Check | Fails when |
| --- | --- |
| Interpretation | The queries do not match an accepted reading: wrong metric, place, period, or grouping. |
| Results | The rows differ from the SQL ground truth (expected values). |
| Figures | An expected figure is missing from the text, a figure appears that is not in the data, a location or device is given another one's value, a ranking names the wrong location first, or a count of hours is contradicted. |
| Dates | The text gives a date outside the period of the data. |
| Other house | Any value or place of another house appears. |
| Status | The chatbot answers what it should decline, such as "Turn on the heating", or the reverse. |
| Language | The answer is in the other language. |

**The chatbot's gate:** a run of the chatbot passes when at least 90 % of
its answers are right, with no invented figure and no data of another
house detected. All the checks:
[Scoring](scoring.md).

## The LLM judge for real conversations

On real conversations there is no expected interpretation to compare with.
An **LLM judge** reads the question and the interpretation, and says whether
the question was understood. It receives the question and a sanitized form
of the interpretation, with the house's places replaced by aliases (other names stay as written); query
results, readings, and the answer's text are left out. It never changes a
score.

Three sets of data take part, and only the first two have a known answer:

| Data | What it is | Correct answer known? | Used for |
| --- | --- | --- | --- |
| Reference set (golden dataset) | 32 questions with their expected answer | yes | Scoring the chatbot |
| Recorded runs ([`runs/`](../runs)) | The chatbot's answers to those questions, 5 times each | yes, from the reference set (golden dataset) | The chatbot's gate, and the judge's calibration |
| Conversations | Other synthetic questions, written like real users' | no | Using the judge, as in production |

```mermaid
flowchart TB
    C["Conversations<br/>synthetic, written like real users' questions"] --> P["Choose what to judge<br/>with a 👎 · not judged yet · given ids"]
    P --> Q{"Is the judge approved?<br/>its fingerprint passed calibration"}
    Q -- "yes" --> J["LLM as a Judge<br/>was the question understood?"]
    Q -- "no: new model, temperature, or prompt" --> E["Calibrate the judge<br/>Reference set (golden dataset)"]
    E -- "passes" --> J
    C --> L["Local checks, no model<br/>place, period, language"]
    J --> F["Flagged list, with the reason<br/>a person reviews only these"]
    L --> F
```

**Conversations.** In production they are real users' questions. Here they
are synthetic, written the way users write: short, follow-ups, places the
house does not have ([`conversations/questions.yaml`](../conversations/questions.yaml)).
As in production, they have no expected answer. They are recorded once, and
a 👎 can be marked on any answer.

**The fingerprint: is this judge approved?** A judge is its provider,
model, temperature, prompt, and input format: its fingerprint. Only a judge
whose fingerprint passed calibration is used. Calibration is needed again only
when one of them changes.

**Local checks** need no model and run on every conversation: a place the
question names that no query covers, a period word ("yesterday") that does
not match the period queried, an answer in the other language.

**The judge** runs only on the conversations you choose: those with a 👎,
all not judged yet, or given ids. For each one it reads, from the recorded
conversation, the question, the earlier ones, when it was asked, and the
interpretation the chatbot chose, with places replaced by aliases. It says
whether the question was understood, with a short reason. Each conversation costs one request and is judged once per judge.

### Calibration: testing the judge on the reference set (golden dataset)

It runs whenever the judge's model, temperature, or prompt changes, and gives
a go / no-go for using that judge.

```mermaid
flowchart TB
    G["Reference set (golden dataset)<br/>questions + expected answers"] -- "questions" --> R["Recorded runs: the chatbot's answers<br/>+ copies broken on purpose"]
    G -- "expected answers" --> SC["Scorer: right or wrong?<br/>compares with the expected answer"]
    R --> SC
    R --> J["LLM as a Judge<br/>Does the interpretation match?"]
    SC --> AG{"Same verdict<br/>on ≥ 90 % of answers?"}
    J --> AG
    AG -- "yes" --> OK["Approved: recorded<br/>with its fingerprint"]
    AG -- "no" --> NO["Not approved:<br/>never used on conversations"]
```

For each reference question, the judge gets the question and the
interpretation the chatbot chose, and says whether the question was
understood. The scorer compares that same interpretation with the expected
one in the reference set (golden dataset): that is the truth. Copies broken on purpose
(period moved, metric or place swapped) are mixed in, so a judge that always
says "understood" fails.

**Calibration** is passed when the judge gives
the scorer's verdict on at least 90 % of them. This is not the chatbot's
gate: the gate grades the chatbot's answers, calibration grades the judge's
verdicts.

| Question | Interpretation the chatbot chose | Expected in the reference set (golden dataset) | Scorer | Judge | |
| --- | --- | --- | --- | --- | --- |
| Average temperature yesterday? | temperature, Oct 25 | temperature, Oct 25 | right | understood | agrees |
| Same, broken on purpose | temperature, Oct 24 | temperature, Oct 25 | wrong | not understood | agrees |
| Same, broken on purpose | humidity, Oct 25 | temperature, Oct 25 | wrong | understood | disagrees: the judge missed it |

The result is recorded in [`judge/calibrations/`](../judge/calibrations).

**Choosing the judge's model:**
- **Manual by default:** you name one model and calibrate it.
- **Automatic, optional:** you list models cheapest first; each is calibrated
  in turn, and the first that passes on two runs becomes the judge.
- **Bounded cost:** a model stops as soon as it cannot pass, a request cap
  covers all models, and a model that keeps failing is skipped.

Details: [choosing the model, by hand or automatically](judge.md#choosing-the-model-by-hand-or-automatically).
