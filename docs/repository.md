# Repository

[Back to the README](../README.md)

## Production runs and live experiments

The production agent produced the [recorded runs](../runs) on synthetic data.
Each run includes the answers, the SQL ground truth (expected values) and the model settings.
The [reference agent](reference-agent.md) uses the same answer format so you can
test another model with the same evaluator.

The production runner scans outgoing provider requests for house names, internal
keys, coordinates and the semantic service token. The runs retain aggregate counts
to keep the production prompts private. The two runs recorded 401 and 402 requests
respectively, with zero findings in either run.

## Layout

```
refset/       questions.yaml, the scorer (refset.go) and its tests, tags.yaml
chat/         the answer types and value formatting the scorer reads
semantic/     the row and period types of the agent's semantic layer
groundtruth/  schema.sql (the tables the data need), fixtures.sql (the synthetic data), the SQL runner
replay/       loading runs, scoring again, summary, tampering tests
agent/        the reference agent: the query_metrics tool, the loop, the OpenAI-compatible and Anthropic clients
judge/        the interpretation judge: prompt.md, aliases, the request scan, altered interpretations, calibration; calibrations/
conversations/  questions.yaml (simulated real questions), log.json and judged.json once recorded, the local checks
runs/<name>/  meta.json, answers.json (the agent's answers and their scores), expected.json (SQL ground truth: the expected values), judge.json (the judge's verdicts)
cmd/chateval  the command line
```

The questions and the data are synthetic. No real home, person, or reading is
in this repository.
