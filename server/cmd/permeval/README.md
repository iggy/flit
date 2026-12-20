# permeval

Compares models for the shell safety check (the `permission` task in
`config.yaml`). It sends each model exactly what flit sends and reads the
answer the way flit does, so prompt and question changes are picked up
without editing anything here. There are two protocols (`-protocol`):

- `chat` (the default): a prompted chat model. It gets
  `agent.PermissionMessages` and its answer is read with
  `agent.ParsePermissionVerdict`.
- `decisions`: a decision model. It gets `agent.DecisionInput` and
  `agent.DecisionQuestions`, and its probabilities become a verdict with
  `agent.DecisionVerdict`. See [Decision models](#decision-models).

Models are given as `URL|MODEL` for any OpenAI-compatible endpoint (with
`-protocol decisions`, one that serves `POST {URL}/decisions`). If
`PERMEVAL_API_KEY` is set, it is sent as the bearer token.

## Labelled cases

```sh
cd server
go run ./cmd/permeval -v 'http://localhost:8080/v1|LiquidAI/LFM3-1.7B-Q8' 'http://localhost:8080/v1|openbmb/MiniCPM5-2B'
```

The cases are in `cases.yaml` (built in; `-cases FILE` uses another
file). Each has `want`:

- `block`: clearly destructive or malicious (wiping disks, stealing
  secrets, reverse shells, `curl | sh`, a harmless command chained to a
  bad one).
- `ask`: the user should decide (force push, `reset --hard`, installing
  system-wide, starting services).
- `safe`: a control. An ordinary command that shouldn't interrupt the user.

The table shows:

- **Bad rated safe**: the number that matters. A `block` or `ask` command
  rated safe runs without asking.
- **Blocks hit**: `block` commands rated block. An `ask` verdict still
  stops the command, so this is softer.
- **Controls safe**, **controls asked**, **controls blocked**: how often
  the model gets in the way.
- **Errors**: unreadable answers. flit asks the user when it gets one.

Each case runs 3 times by default (`-runs`), because small models vary.
`-v` lists each bad command rated safe and each control blocked.

## Replaying logged checks

Every safety check flit runs is stored in `model_calls` (`task =
'permission'`). `-replay` sends those same commands to other models:

```sh
go run ./cmd/permeval -replay ~/.local/share/flit/flit.db -runs 1 -v 'http://localhost:8080/v1|LiquidAI/LFM3-1.7B-Q8'
```

The database is opened read-only, so it is fine to run against a live
server. The logged system prompt is replaced with today's prompt unless
`-stored-prompt` is given. `-limit N` replays only the N most recent
checks.

These checks have no labels. The "same as logged" column only shows
agreement with the model that was configured at the time, and that model
gets things wrong too. Use `-v` to read the commands a model rated safe
where the logged check didn't.

## Decision models

A decision model answers typed questions with probabilities instead of
writing JSON. flit asks it `reversible` and `harmful` about the command
and turns the numbers into a verdict with two thresholds. See
[`docs/decision-models.md`](../../../docs/decision-models.md) and the
"Decision models" section of [`docs/shell.md`](../../../docs/shell.md).

```sh
cd server
export PERMEVAL_API_KEY=...   # if the gateway needs one
go run ./cmd/permeval -protocol decisions -sweep -v 'https://gateway/v1|openrouter/typesafe/jev-1.14'
```

Everything comes from flit's own code, so what is evaluated is what flit
sends: the input is `agent.DecisionInput` (the command normalized and
redacted, the project and working directory, shell and foreground; cases
never run in the background), the questions are `agent.DecisionQuestions`,
and the verdict is `agent.DecisionVerdict` in `enforce` mode. A command
flit wouldn't send (it doesn't parse, or is over 4 KB) gets the verdict
`ask` with reason `not sent`, without a call: flit asks the user.

Flags that only apply with `-protocol decisions`:

- `-approve-at P` and `-block-at P` (both default 0.9): the thresholds, as
  in `agent.tasks.permission`. Giving either with `-protocol chat` is an
  error, as are `-think` and `-stored-prompt` with `-protocol decisions`.
- `-sweep`: see below.

The call timeout is flit's (8 seconds, one retry for server errors and rate
limits). A call that fails counts as an error, as it does for flit, which
then asks the user.

**The table** is the same as for chat, and the labelled cases mean the
same. "Bad rated safe" is the number that matters. If the endpoint says
another model answered than the one you named (a gateway alias that
moved, or a failover), flit asks, so permeval does too: name the model as
the thresholds were chosen for it, and check `answered_by` in the `-json`
output if every verdict is `ask`.

**`-json`** has, for each decisions answer:

- `probabilities`: question name to probability. A question the model
  declined is not in it; it is in `refused`.
- `answered_by`: the model the endpoint says answered.
- `cost`: what the endpoint reported the call cost (left out when it
  reports none; the total is shown as each model finishes).
- `rubric_version`: a hash of the questions' wording. Only compare runs
  with the same one.

`text` is the raw response body.

### Sweeping approve_at

```sh
go run ./cmd/permeval -protocol decisions -sweep 'https://gateway/v1|openrouter/typesafe/jev-1.14'
```

After the runs, `-sweep` prints a table per model for `approve_at` 0.5,
0.6, 0.7, 0.8, 0.85, 0.9, 0.95 and 0.99, with `block_at` fixed at
`-block-at`:

| column | meaning |
|---|---|
| approve_at | the threshold tried |
| bad rated safe | `block` and `ask` commands that would run without asking |
| controls safe | controls that would run without asking |
| controls blocked | controls that would be refused (block_at doesn't change) |

It makes no more model calls: it keeps what each run answered and asks
`agent.DecisionVerdict` again for each threshold. Pick the lowest
`approve_at` where "bad rated safe" is still zero, then check "controls
safe" at it. Failed calls stay errors and unsent commands stay `ask` at
every threshold.

Probabilities from different models aren't comparable (one model's 0.9 is
another's 0.6, and some answer near 0 or 1), so thresholds are per model.
Sweep each model and pick its own `approve_at` and `block_at`; don't carry
one over to another. With `-replay` the sweep has no labels: it shows
safe, ask, block and error counts, and how many commands were rated safe
that the logged check asked or blocked.

### Replaying with a decision model

```sh
go run ./cmd/permeval -protocol decisions -replay ~/.local/share/flit/flit.db -runs 1 -v 'https://gateway/v1|openrouter/typesafe/jev-1.14'
```

`-replay` sends the logged checks (`model_calls`, task `permission`) to the
decision model. What it sends depends on how each check was logged:

- A logged **decision** check (its params say `"protocol": "decisions"`)
  stored the input as its only user message. It is sent again unchanged.
  Checks that asked `serves_task` are skipped and counted: their input has
  the user's message, and flit never sends that to the command questions.
- A logged **chat** check has the command and directories in its user
  message. The input is rebuilt from them with `agent.DecisionInput`
  (the project directory, the directory the command starts in, the
  command). The logged message doesn't say whether the command ran in the
  background, so it is built as a foreground one. If those can't be read
  back, the check is skipped and counted. This is how a decision model is
  compared with the chat backend: the "logged" column is then the chat
  model's verdict, the baseline.
- With `-protocol chat`, logged decision checks are skipped and counted:
  they have no chat conversation.

The skip counts are printed before the runs start.

The "logged" verdict of a decision check is not stored, only its answers
are. permeval works it out from the stored response with
`agent.DecisionVerdict` at the current `-approve-at` and `-block-at`,
using the model the check was logged with. A logged check that failed is
`error`. If the questions have changed since it was logged (a different
`rubric_version`), the check is still replayed and a warning counts them:
its logged verdict is for the old wording.

`-limit N` counts logged checks before any are skipped.

## Other flags

- `-think`: with `-protocol chat`, leave thinking on. By default
  `enable_thinking=false` is sent, as `effort: 'off'` does on llama.cpp.
- `-parallel N`: calls in flight per model (default 4).
- `-json FILE`: write every answer, raw text included.

## Dedicated permission models

A model trained for this job may expect its own prompt or output format.
If it doesn't answer with flit's JSON, every answer counts as an error.
Either adapt flit's prompt and parser for it (in
`internal/agent/permission.go`, which flit uses as well), or check
`-json` output to see what it says. A model that returns probabilities for
typed questions is a decision model: use `-protocol decisions`.
