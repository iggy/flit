# permeval

Compares models for the shell safety check (the `permission` task in
`config.yaml`). It sends each model exactly the conversation flit sends
(`agent.PermissionMessages`) and reads the answer the way flit does
(`agent.ParsePermissionVerdict`), so prompt changes are picked up without
editing anything here.

Models are given as `URL|MODEL` for any OpenAI-compatible endpoint. If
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

## Other flags

- `-think`: leave thinking on. By default `enable_thinking=false` is sent,
  as `effort: 'off'` does on llama.cpp.
- `-parallel N`: calls in flight per model (default 4).
- `-json FILE`: write every answer, raw text included.

## Dedicated permission models

A model trained for this job may expect its own prompt or output format.
If it doesn't answer with flit's JSON, every answer counts as an error.
Either adapt flit's prompt and parser for it (in
`internal/agent/permission.go`, which flit uses as well), or check
`-json` output to see what it says.
