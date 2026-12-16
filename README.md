# promptcheck

[![CI](https://github.com/zips/promptcheck/actions/workflows/ci.yml/badge.svg)](https://github.com/zips/promptcheck/actions/workflows/ci.yml)

Regression tests for prompts. Run a file of test cases against any command that wraps your model, and fail the build when the answers stop meeting expectations.

You change a prompt to fix one case and quietly break three others. promptcheck makes that visible: write down the inputs you care about and what a good answer must contain, then run them after every prompt or model change. It works with any provider, because it only needs a command that reads the input and prints the answer. Go, standard library only, one binary.

```console
$ promptcheck --cmd "python classify.py" cases.jsonl
PASS  refund-request  (1.2s)
FAIL  angry-customer  (0.9s)
      json_fields priority: expected "high", got "normal"
PASS  reply-is-short  (1.1s)
3 cases, 2 passed, 1 failed
```

## Install

```bash
go install github.com/zips/promptcheck@latest
```

## Write cases

One JSON object per line. Blank lines and lines starting with `#` are skipped.

```json
{"name": "refund-request", "input": "I was charged twice, I want my money back", "expect": {"json": true, "json_fields": {"category": "billing"}}}
{"name": "angry-customer", "input": "This is the third time I am writing!!", "expect": {"json_fields": {"priority": "high"}, "not_contains": ["calm down"]}}
{"name": "reply-is-short", "input": "Where is my order?", "expect": {"max_chars": 400}}
```

| Check | Passes when |
| --- | --- |
| `equals` | The output is exactly this text, ignoring space at the ends |
| `contains` | Every listed phrase appears, ignoring case |
| `not_contains` | None of the listed phrases appears, ignoring case |
| `regex` | The pattern matches somewhere in the output |
| `max_chars` | The output is no longer than this |
| `json` | The whole output is valid JSON |
| `json_fields` | Each path has exactly this value. Paths use dots and list positions: `order.items.0.sku` |

A case may use several checks; all must pass, and every failure is listed. A case with no checks is refused, because it could never fail.

## Run

```bash
promptcheck --cmd "python classify.py" cases.jsonl
promptcheck --cmd "./ask.sh" --jobs 4 --timeout 30s cases.jsonl
promptcheck --cmd "node bot.js" --json cases.jsonl > report.json
```

The command is run once per case through `sh -c`. It receives the case's `input` on standard input and must print the answer on standard output. The case name is in the `PROMPTCHECK_CASE` environment variable.

| Option | Meaning |
| --- | --- |
| `--cmd` | The command to test. Required |
| `--jobs` | How many cases to run at once. Default 1 |
| `--timeout` | Time allowed per case. Default 60s |
| `--json` | Print a JSON report with each case's output |

| Exit code | Meaning |
| --- | --- |
| 0 | Every case passed |
| 1 | At least one case failed |
| 2 | The cases file or the arguments are wrong |

A command that exits with an error or runs past the timeout counts as a failed case.

## Limits

- The checks are exact rules. It does not use a model to judge whether an answer is good.
- Models vary from run to run. A case that fails once in five needs a looser check or a fixed temperature; promptcheck does not retry.
- Each case costs one real call to your model.
- It needs `sh`, so it runs on macOS and Linux. Windows is untested.

## Develop

```bash
go vet ./...
go test -race ./...
```

MIT licensed.
