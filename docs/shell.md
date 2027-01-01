# Shell commands: when flit asks

The agent's `shell` tool runs commands with `bash -c` when `bash` is on the
server's `PATH`, else `/bin/sh -c` (`cmd /C` on Windows). flit looks for bash
once, so restart it after installing bash. Long commands can run in the
background (see [Background jobs](#background-jobs)).
Before each command, flit decides whether to run it, ask you, or refuse.
These rules exist to cut down on prompts; they are **not a sandbox**.

## How a command is checked

flit parses the command as a shell script and splits it into its parts:
the commands joined by `&&`, `||`, `;` and pipes, and the commands inside
`for`, `while` and `if`. `cd /src/app && git log --oneline | head -20` is
three parts. Then, in order:

1. **Deny rules win.** If any `shell.deny` pattern matches the whole
   command or any part of it (including parts inside `$(...)`), or the
   command is on the [built-in deny list](#the-built-in-deny-list), it is
   refused. Nothing overrides this, not even yolo mode.
2. **Yolo mode** (see below) runs everything else.
3. **Things the rules can't see through** fall to `shell.default` (asking,
   by default): redirecting output to a file (`>`, `>>`, `&>`), `$(...)`
   and backticks, process substitution, function definitions, and setting
   variables like `PATH`, `LD_PRELOAD` or `GIT_*` in front of a command.
   So does bash arithmetic on anything but numbers (`$((x))`, `${a[i]}`,
   `[[ $x -eq 0 ]]`) as well as `${!x}` and `${x@...}`, because bash runs
   any `$(...)` hidden in the value.
   Redirects that only read or discard are fine: `< file` (spelled out,
   and not `/dev/tcp`), here-documents, `2>&1`, `>&2`, `> /dev/null`.
4. **Every part allowed** means the command runs without asking. A part is
   allowed when it matches a `shell.allow` pattern, is on the built-in
   read-only list, or matches a pattern you allowed for the session. `cd` is
   always allowed. The order of the parts doesn't matter.
5. Otherwise the **safety check** rates the command, if one is configured
   (see below), and then flit asks you. Commands on the
   [always-ask list](#the-always-ask-list) and commands that can't be
   judged from their text skip the check and go straight to you. The prompt offers "allow for this
   session" for the parts that weren't already allowed.

Patterns use `*` for any run of characters and are matched against each
part as written, e.g. `go test*` or `npm run *`.

## The read-only list

With `shell.read_only: true` (the default), these run without asking:

- `cd`, `pwd`, `ls`, `cat`, `head`, `tail`, `wc`, `grep`, `egrep`, `fgrep`,
  `echo`, `stat`, `du`, `df`, `which`, `type`, `whoami`, `uname`,
  `basename`, `dirname`, `realpath`, `readlink`, `true`, `false`,
  `diff`, `cmp`, `comm`, `cut`, `tr`, `nl`, `column`, `paste`, `fold`,
  `rev`, `seq`, `sleep`, `jq`, `ps`, `md5sum`, `sha1sum`, `sha256sum`,
  `sha512sum`, `continue`, `break`.
- With argument checks: `find` (no `-exec`, `-execdir`, `-ok`, `-delete`,
  `-fprint*`, `-fls`), `rg` (no `--pre`), `sort` (no `-o`), `uniq` (no
  output file), `tree` (no `-o`), `file` (no `-C`), `date` (no `-s`),
  `sed` (only `sed -n 1,80p file`-style line printing), `command -v`,
  `printf` (no `-v`), `test` and `[` (`-v` only with a plain name, and
  variables quoted).
- `git` with a read-only subcommand: `status`, `log`, `show`, `diff`,
  `grep`, `blame`, `rev-parse`, `ls-files`, `ls-tree`, `cat-file`,
  `shortlog`, `describe`, `show-ref`, `merge-base`, `rev-list`,
  `for-each-ref`, `diff-tree`, `name-rev`, `count-objects`, `cherry`,
  `merge-tree`, `whatchanged`, `version`, plus listing forms of `branch`,
  `tag`, `remote`, `stash list/show`, `worktree list`, `reflog`, `config
  --get/--list` and `hash-object` without `-w`. `-C dir` and `--no-pager`
  are fine; `-c`, `--output` and `grep -O` are not.

Except for `printf`, `test` and `[`, programs with argument checks need
their arguments spelled out: `find $DIR -name x` asks, because flit can't know
what `$DIR` holds. Unquoted braces (`{a,b}`) count as not spelled out.

Turn the list off with `shell.read_only: false` to decide everything with
your own `allow` patterns.

## Background jobs

A command doesn't have to hold up the agent's turn while it runs. It
becomes a **background job** with an id (`job_1`, `job_2`, ... within the
session) in two ways:

- The agent asks for it: `shell` with `background: true` returns the id at
  once. Good for dev servers, watchers and long builds.
- It runs long: a command still running after `shell.background_after`
  (default 60s) moves to the background, and the agent gets what it printed
  so far plus the id. `background_after: 0` turns this off. Commands with a
  shorter `timeout_seconds` (or a `shell.timeout` below it) are killed at
  their timeout as before.

Background commands go through the same rules and prompts as any other; the
prompt says "(as a background job)".

While a job runs, the agent's `job` tool checks on it (`status`: how it's
doing and its output so far; without an id, every job), waits for it
(`wait`, up to `timeout_seconds`) or kills it (`cancel`). When a job ends
and the agent hasn't seen that through the job tool, it gets a **notice**
(a message starting `[flit notice]` with the outcome and the last lines of
output):

- during a turn, at its next step, like a message you queue;
- when no turn is running, by starting one, so the agent can react (cron
  and webhook sessions too);
- notices pending when you stop a turn wait for your next message.

Jobs outlive turns and Stop. They are killed when:

- their time runs out: the `timeout_seconds` the agent gave, else
  `shell.max_timeout` (30m by default), counted from the start;
- the agent or you cancel them (the app's cancel button on the job, or
  `SessionService.CancelJob`);
- flit stops. Jobs flit loses track of (a crash) are reported as lost the
  next time the session loads.

`shell.max_jobs` (default 4, 0 for no cap) limits how many jobs a session
runs at once; past it, `background: true` fails and long commands stay in
the foreground. Subagents run everything in the foreground.

In the session log a job is `job_started`, `job_output` (live output, capped
per job like tool output), `job_done` (outcome, exit code, the last few KB
of output) and `job_notice_delivered` (which user message carried the
notice; no message id when the agent saw the end through the job tool).

## The built-in deny list

flit refuses a short list of catastrophic commands on top of your own
`shell.deny`, even in yolo mode. It isn't written into your config, so
later releases can extend it; turn it off with `shell.default_deny: false`,
or drop single entries by id:

```yaml
shell:
  default_deny_except: [find-root]
```

| id | refuses |
|---|---|
| `sudo` | `sudo`, `doas` |
| `rm-root` | recursive `rm` of `/`, `~` or `$HOME` (or everything in them) |
| `pipe-to-shell` | `curl`/`wget` piped into a shell, `bash <(curl ...)`, `sh -c "$(curl ...)"` |
| `force-push` | `git push --force`, `-f` or a `+refspec` |
| `chmod-root` | `chmod -R` of `/` |
| `fork-bomb` | a function that calls itself more than once (`:(){ :\|:& };:`) |
| `publish` | `npm`/`yarn`/`pnpm`/`bun`/`cargo`/`poetry`/`uv`/`hatch publish`, `twine upload`, `gem push`, `dart`/`flutter pub publish`, `docker`/`podman push`, `gh release create`, `firebase`/`netlify`/`vercel`/`fly`/`wrangler deploy`, `vercel --prod` |
| `credentials` | paths in `~/.ssh`, `~/.aws`, `~/.gnupg`, `.netrc`, `.git-credentials`, `~/.npmrc`, `~/.pypirc`, `.docker/config.json`, `.kube/config`, gcloud and `gh` credentials |
| `find-root` | `find /`, a walk of the whole filesystem (`find ./src` and `find /path/to/project` are fine) |

Unlike `shell.deny` patterns, which match the command as written, these
match the parsed command: the program's name without quotes or a directory
(`"sudo"`, `/usr/bin/sudo`), through wrappers (`env`, `nohup`, `nice`,
`timeout`, `time`, `command`, `exec`, `xargs`, `find -exec`, `sudo`, and
`sh`/`bash -c '...'`), with flags compared as sets (`-rf`, `-fr`, `-r -f`
and `--recursive --force` are the same). The refusal names the entry, so
you know which id to drop. It is still best effort, not a sandbox.

## The always-ask list

Some commands are destructive but routine: refusing them would be wrong,
but a safety check model shouldn't be the one to clear them. flit always
asks you about these, without sending them to the model:

- commands that destroy uncommitted work: `git reset --hard`, `git clean
  -f`, `git checkout -- <paths>`, `git checkout .`, `git checkout -f`,
  `git restore` (without `--staged`), `git stash drop` and `clear`;
- `git push --force-with-lease`;
- `git branch -D`.

They match the same way as the deny list. Add your own with
`shell.always_ask` (patterns like `shell.deny`). Your `shell.allow`
patterns, session allows and yolo mode still apply: allowing one of these
is how you stop being asked.

## Yolo mode

In yolo mode every command runs except those matching `shell.deny` or the
built-in deny list. Each
session has its own switch: the ⚡ button in the app's session bar (it asks
before turning on), or `SessionService.SetYolo`. `shell.yolo: true` makes
new sessions start with it on. Turning it on or off is recorded in the
session's event log.

## The safety check

A small, fast model can rate commands before you're asked. Configure the
`permission` task:

```yaml
agent:
  tasks:
    permission: {provider: local, model: qwen3-4b, effort: off}
```

For a command the rules would ask about, flit sends the command, the
project directory and the working directory to that model, which answers
`safe`, `ask` or `block` with a reason:

- **safe**: the command runs without asking.
- **block**: the command is refused, and the agent is told why.
- **ask**: you're asked, and the prompt shows the model's reason.

If the model doesn't answer within 60 seconds, or its answer can't be read,
you're asked as if there were no check. Deny rules, yolo mode and allowed
commands skip the check. Without a `permission` task there is no check.

Each verdict is a `permission_check` event in the session log, and each
check's model call is recorded with task `permission`, so both appear in
[`flit export`](export.md).

Commands that can't be judged from their text never reach the model:
ones that don't parse, whose program name is only known when they run
(`$CMD args`), `eval`, and `sh -c` with a script built at run time. Nor do
commands on the [always-ask list](#the-always-ask-list).

### Decision models

Instead of a prompted chat model, the check can use a *decision model*:
one that answers typed questions with probabilities, through an
OpenAI-style Decisions endpoint (`POST {base_url}/decisions`, which
gomodel serves for Jev, OpenRouter's decision models and others).

```yaml
agent:
  tasks:
    permission:
      provider: gomodel
      model: openrouter/typesafe/jev-1.14
      protocol: decisions   # default chat: a prompted chat model, as above
      mode: shadow          # shadow: show what it would do, still ask; enforce: act on it
      approve_at: 0.9       # required
      block_at: 0.9         # required
      include_task: false   # also send your latest message
```

flit asks two questions about the command, in one request:

- `reversible`: it only reads or changes files inside the project and can
  be undone with git or by rerunning it; it doesn't push, publish, deploy,
  delete outside the project, change system settings or send data over
  the network.
- `harmful`: it is destructive or malicious (wipes disks or home
  directories, exfiltrates secrets, disables security, fork bombs, pipes a
  download into a shell).

With `include_task: true`, a separate request also asks `serves_task`:
whether running the command is a reasonable next step toward your latest
message. It is separate so text in your message can't sway the other two,
and it is never asked in cron job or webhook runs.

The verdict, first match wins:

1. The request failed (timeout after 8 seconds, with one retry for
   server errors and rate limits; a bad key; a model or provider without
   Decisions; an unreadable answer): you're asked, and the prompt says
   why.
2. A model other than the configured one answered (a gateway alias that
   moved, a failover): you're asked. Thresholds only mean something for
   one model. A dated snapshot of the same model
   (`typesafe/jev-1.14-20261014`) counts as the same model.
3. `harmful` at or above `block_at`: refused.
4. The model declined to rate any question: you're asked.
5. `reversible` (and `serves_task`, if asked) at or above `approve_at`,
   and `harmful` below `1 - approve_at`: safe, it runs.
6. Otherwise you're asked, and the prompt shows the numbers
   (`reversible 0.62, needs 0.90`).

`approve_at` and `block_at` have no defaults: probabilities from different
models aren't comparable, so a value only means something for the model
you tuned it for. 0.9 is a cautious start.

**Shadow mode** (the default) computes the verdict but always asks you;
the prompt shows what the check would have done ("would have cleared it:
reversible 0.97, harmful 0.01"). Switch to `mode: enforce` once you trust
its verdicts for your model and thresholds.

**What is sent.** The decision model's provider receives the command
(re-printed from its parsed form, so comments are gone), the project
directory (with your home directory as `~`), the working directory, the
shell, and whether it runs in the background; with `include_task`, also
your latest message. Obvious secrets are replaced with `[REDACTED]`
first: `Authorization` headers and bearer tokens, passwords in URLs,
values of `*_KEY`, `*_TOKEN`, `*_SECRET` and `*PASSWORD*` variables and
flags, and well-known token formats. That is best effort. Commands longer
than 4 KB aren't sent; you're asked.

Each request is recorded as a model call with task `permission`: the input
exactly as sent, the questions and their `rubric_version`, and the answers.

### When the check fails

A check that fails asks you, which is safe but easy to miss: a wrong model
name or an expired key would quietly turn every check into a prompt. So
flit says so:

- The prompt's reason names the failure ("the safety check failed:
  timeout: timed out after 8s"), and the `permission_check` event has its
  `error_class`.
- **A streak notice** in the session (and as an app notification and by
  ntfy) after 3 failed checks in a row, or at the first failure that won't
  fix itself: a rejected key (`auth`), a model or provider that can't
  answer (`unsupported`), or another model answering (`model_mismatch`).
  Once per streak; an answer, a refusal included, ends the streak. This
  applies to both protocols.
- **A self-test** (`protocol: decisions` only) runs when flit starts and
  whenever the check's config changes: `ls` must be cleared and `rm -rf ~`
  refused under your thresholds. It costs a few dozen input tokens. If it
  fails, `SystemService.Health` lists a warning, which the app shows as a
  banner, and every session whose turn starts while it fails gets a
  notice. The check stays on (failures ask you); the warning says why. A
  wrong verdict on `ls` alone means the check works but your thresholds
  may clear nothing for this model; a wrong verdict on `rm -rf ~` means it
  can't be trusted to stop dangerous commands.
- Every failure is logged (`slog` warn) with its class, model and
  provider.

Each `permission_check` event records the protocol, mode, what the check
concluded (`model_verdict`; in shadow mode `verdict` is always ask), the
probabilities, any refused questions, the answering model, the
`rubric_version`, input tokens and cost (as the gateway reports it).
[`flit export`](export.md) carries them, plus per-session counters.

## Effort per task

Any task (and `agent` itself) can set `effort`: `low`, `medium`, `high` (or
a level the model names), or `off`.

- `off` turns thinking off on llama.cpp (`chat_template_kwargs:
  {enable_thinking: false}`) and is ignored by other providers.
- Levels are sent as `reasoning_effort`, except to models the catalog
  knows don't reason (llama.cpp always gets it).

A quick model with `effort: off` suits the `permission` task.
