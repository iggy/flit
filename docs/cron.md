# Cron jobs: prompts on a schedule

A cron job is a prompt flit runs on a schedule, unattended. Each run is a
new session in the job's project, so you can open it, keep chatting in it,
rate it or fork it like any other session.

## Job files

Each job is a Markdown file in `crons_dir` (default `crons/`, next to
`config.yaml`). The YAML frontmatter says when and how the job runs, and
the body is the prompt. The file name without `.md` is the job's name:
`morning-ci.md` is `morning-ci`.

```yaml
---
schedule: weekdays at 8:30     # required; see Schedules
project: flit                  # name or id; default Scratch
dir: ~/projects/flit           # default the project's directory
role: qa                       # a role from roles_dir
model: {provider: local, model: qwen3-4b, effort: off}
enabled: true                  # default true
ask: deny                      # deny (default) or wait
ask_timeout: 1h                # with ask: wait; default 1h
yolo: false                    # default false
allow: ["gh pr merge*"]        # shell patterns for this job only; see below
deny: ["git push --force*"]
timezone: Europe/Berlin        # default the server's
catch_up: 1h                   # default 1h; 0 never catches up
keep_runs: 50                  # default 50
precheck: git fetch -q && test -n "$(git log HEAD..@{u})"   # see Prechecks
precheck_timeout: 1m           # default 1m
precheck_record: false         # default false
---
Check CI on main and the open PRs. Report anything red, with the failing step.
```

Only `schedule` is required, plus a non-empty prompt. As in `config.yaml`,
unknown keys are errors. A job file with errors never runs. The error
shows in the app, in `flit cron list` and in the server log; the other
jobs are not affected.

flit rereads the directory every few seconds, so new, changed and removed
files take effect without a restart.

A job in Scratch with no `dir` runs in a directory of its own,
`<data dir>/cron/<job>`.

## Schedules

- **Cron syntax**: five fields (minute, hour, day of month, month, day of
  week), e.g. `30 8 * * 1-5`, `*/15 * * * *`, `0 9 1 * *`. Lists, ranges,
  steps, and month and day names work. Also `@hourly`, `@daily`, `@weekly`,
  `@monthly` and `@yearly`.
- **Intervals**: `every 30m`, `every 2h`, `every minute`, `every hour`.
  These count from midnight, so `every 30m` runs on the hour and the half
  hour. The interval can be 1 minute to 24 hours.
- **Days and a time**: `daily at 9:00`, `weekdays at 8:30`,
  `weekends at 10`, `mondays at 10`, `mon, wed and fri at 17:30`,
  `daily at 7pm`.
- **Once**: `in 20m`, `in 2h`, `in 1d`, or `at 2026-10-22 09:00`. After it
  runs, flit sets `enabled: false` in the file. `in ...` counts from when the
  file was last saved, so the `cron` tool writes these as `at <time>`.

Times are the server's local time unless `timezone` (an IANA name) is set.

## How a run works

- The session is titled `<job> · <date time>` and starts with a `cron_run`
  event that says which job and schedule started it. The prompt you see as
  the first message has a short preamble: nobody is watching, finish with a
  short report, and reply exactly "nothing to report" if there is nothing
  to report.
- **The model** is the job's `model`, else its role's, else
  `agent.tasks.cron`, else the chat default. Nothing about a run needs a
  big model.
- **Overlap**: if a run is still going when the job is due again, that slot
  is recorded as skipped. Runs never stack.
- **Precheck**: if the job has one, it runs first and can skip the slot
  (see Prechecks).
- **Missed runs** (flit was off, the laptop was asleep): when flit starts, a
  job that missed its last slot within `catch_up` runs once, however many
  slots it missed. The same holds while flit runs: after a long sleep, it
  runs once and then goes back to its schedule.
- **Results**: each run is recorded with a state: ok, needs attention
  (something was refused), failed (the turn ended in an error or was
  interrupted) or skipped (the previous run was still going, or the
  precheck said no with `precheck_record`). The summary is the first line
  of the final reply.
- **Old runs**: the sessions of the newest `keep_runs` runs stay in the
  session list. Older ones are archived. They leave the list but are not
  deleted, so `flit export` and ratings still see them.

## Prechecks: skip a run without starting the model

`precheck` is a shell command flit runs before each scheduled or catch-up
run, in the run's working directory (with the same shell as the
agent's commands: `bash -c` if there is a bash, else `/bin/sh -c`; `cmd /C` on
Windows). Exit 0 and the run goes ahead. Any other exit, a timeout
(`precheck_timeout`, default 1m) or a command that can't start skips that
slot: no session, no model, no notification. Use it for jobs that usually
have nothing to do, so polling every few minutes costs nothing:

```yaml
---
schedule: every 10m
project: flit
precheck: |
  git fetch -q
  test -n "$(git log HEAD..@{u})"
---
New commits landed on main. Review them and report anything risky.
```

- **Run now** (the app, `flit cron run`, the `cron` tool) skips the
  precheck: you asked for a run, so it runs.
- **Recording skips**: by default a skip is not a run, so a job that
  polls often doesn't fill its history. The job shows its latest check
  (passed, or skipped with the exit code and the end of its output) in
  the app, in `flit cron list` and in the `cron` tool's list. Set
  `precheck_record: true` to also record each skip as a skipped run. The
  latest check is kept in memory, so it is empty again after a restart.
- **Overlap**: if a run is still going when the job is due, the slot is
  skipped as usual, without running the precheck. If the previous
  precheck is still running, the slot is dropped.
- The precheck is not a session command. Shell rules, approval and yolo
  don't apply to it: it runs as written, like a command in your crontab.
  For the same reason the `cron` tool can't set or change it (it keeps
  what the file says); only you can, by editing the file.

## Permission prompts while unattended

Nobody is there to click Allow. The normal rules still apply first, in the
same order as always: deny rules, allow rules, the read-only list, yolo
mode, and the safety check (see [shell.md](shell.md)). Only what would
still ask is affected:

- `ask: deny` (the default): the command is refused at once. The model is
  told it isn't allowed in an unattended run and to mention it in its
  report. The run goes on and ends as **needs attention**, listing the
  refused commands.
- `ask: wait`: the prompt is held, and you can answer it from the app as
  usual. If nobody answers within `ask_timeout`, it is refused as above.
- `yolo: true` runs every command that no deny rule matches, the same as
  yolo mode in a session. Deny rules always win.

### Rules for one job: `allow` and `deny`

A job's own `allow` and `deny` patterns are added to `shell.allow` and
`shell.deny` in `config.yaml` for that job's runs only. They work like
the global ones (see [shell.md](shell.md)): `allow` lets matching
commands run without asking, and `deny` refuses matching commands, yolo
mode included. A global deny rule can't be undone by a job's `allow`.
Use them to give one job a command you don't want allowed everywhere:

```yaml
---
schedule: daily at 6:00
project: my-site
allow: ["gh pr list*", "gh pr checks*", "gh pr merge * --squash*"]
---
Merge open Renovate PRs whose checks all pass. Report what you merged.
```

The run's prompt lists the job's `allow` patterns, so the model knows it
may use them. The patterns apply while the run's turn lasts; if you keep
chatting in the session afterwards, the global rules apply as usual.
Like `precheck`, only you can set them, by editing the file: the `cron`
tool can't set or change them, and keeps what the file says.

## Creating jobs from a chat: the `cron` tool

Sessions have a `cron` tool that lists, creates, edits, removes and runs
jobs. You can say "every other weekday morning before nine, check the
nightly build". The model turns that into one of the supported schedule
forms and tells you what it picked. **Creating, editing and removing a job
always asks you first**, even in yolo mode, because it schedules work that
runs later with nobody watching. When the tool edits a file, it rewrites
the file, and comments in it are lost. It can't set `allow`, `deny` or
`precheck`, but an edit keeps them, so an edit that changes the prompt of
a job with `allow` patterns keeps those patterns too; check what it asks
you to approve.

## In the app

The project side pane on desktop has a Cron section, and phones have a
Crons screen. Each job shows its schedule in words, its next run, and its
last run's state and summary, with Run now and an enable/disable switch.
Opening a job lists its runs, and each run opens its session. Sessions
that are cron runs carry a badge.

While the app is connected, it shows a local notification when a run
finishes with a report, needs attention or fails. It uses the existing
notification settings. Runs with nothing to report stay quiet.

## Notifications when the app is closed: ntfy

flit has no push service. For results on your phone when the app isn't
running, point `notify.ntfy` at an [ntfy](https://ntfy.sh) topic: ntfy.sh
(pick a long random topic name) or your own server. This is off by
default.

```yaml
notify:
  ntfy: https://ntfy.sh/flit-7f3c9a1e2b
  ntfy_headers:
    Authorization: Bearer ${NTFY_TOKEN}   # ${VAR} is read from the environment
```

flit posts a run that finished with a report, needs attention, or failed.
Runs with nothing to report are not posted. Sessions post too when a turn
runs long (see [long turns](sessions.md#long-turns)), and when an approval
prompt has waited `notify.prompt_after` (default 2m) without an answer (see
[tools](sessions.md#tools)).

## API and CLI

`CronService` has `ListCronJobs`, `GetCronJob`, `RunCronJob`,
`SetCronJobEnabled` (it rewrites `enabled:` in the file and keeps the rest)
and `ListCronRuns`. `Session.cron_job` names the job a session ran for.
`ListSessions` leaves archived sessions out unless you set
`include_archived`.

From a shell on the server's machine:

```sh
flit cron list            # jobs, schedules, next and last runs
flit cron run morning-ci  # run now and wait for the result (--no-wait to not wait)
```
