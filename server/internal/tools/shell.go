package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/iggy/flit/server/internal/config"
)

// shellKeep is how much output the shell tool holds at each end before
// Truncate trims it for the model.
const shellKeep = 1 << 20

var shellTool = Tool{
	Name: "shell",
	Description: "Run a shell command (" + shellUsage() + ") and return its combined stdout and stderr " +
		"and exit code. The command starts in the working directory (or workdir), in a new shell each call, so a cd " +
		"doesn't carry over to the next one; don't start commands with cd into the working directory. " +
		"Some commands need the user's approval first. Long output is cut to its start and end.",
	Schema: shellSchema,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) Result {
		var a shellArgs
		if err := decode(raw, &a); err != nil {
			return errorf("%v", err)
		}
		if strings.TrimSpace(a.Command) == "" {
			return errorf("command is empty")
		}
		if a.Background && env.Jobs == nil {
			return errorf("background jobs can't run here; run the command without background")
		}
		dir, err := resolve(env.Dir, a.Workdir)
		if err != nil {
			return errorf("%v", err)
		}

		check := CheckShell(a.Command, Rules{Shell: env.Shell, Session: env.SessionAllowed, Yolo: env.Yolo})
		var assessed string
		if skip, ok := check.SkipAssess(); ok && env.Assess != nil {
			assessed = skip
		} else if check.Decision == Ask && env.Assess != nil {
			switch v := env.Assess(ctx, AssessRequest{Command: a.Command, Dir: dir, Background: a.Background}); v.Verdict {
			case VerdictSafe:
				check.Decision = Allow
			case VerdictBlock:
				return errorf("flit's safety check refused this command: %s. Do not retry it; find another way or ask the user", v.Reason)
			case VerdictAsk, VerdictError:
				assessed = v.Reason
			}
		}
		switch check.Decision {
		case Deny:
			return errorf("the command is denied by flit's shell rules (%s); do not retry it, find another way or ask the user", check.Reason)
		case Ask:
			if env.Approve == nil {
				return errorf("the command needs approval and no one can approve it")
			}
			detail := a.Command
			if a.Workdir != "" {
				detail = fmt.Sprintf("%s\n(in %s)", a.Command, rel(env.Dir, dir))
			}
			if a.Background {
				detail += "\n(as a background job)"
			}
			ok, err := env.Approve(ctx, Approval{
				Title: "Run shell command", Detail: detail, SessionPatterns: check.Patterns, Reason: assessed,
			})
			if errors.Is(err, ErrNotApproved) {
				return errorf("%v", err)
			}
			if err != nil {
				return errorf("approval failed: %v", err)
			}
			if !ok {
				return errorf("the user denied this command; do not retry it unchanged")
			}
		}

		return runShell(ctx, env, dir, a.Command, a)
	},
}

// shellSchema is the shell tools' arguments.
const shellSchema = `{"type":"object","properties":{
"command":{"type":"string","description":"The command line"},
"workdir":{"type":"string","description":"Directory to run in, relative to the working directory (default .). Use this instead of starting the command with cd"},
"timeout_seconds":{"type":"integer","description":"Kill the command after this many seconds (default from config)"}
},"required":["command"]}`

// shellJobSchema is shellSchema with background, for sessions that can run
// background jobs.
const shellJobSchema = `{"type":"object","properties":{
"command":{"type":"string","description":"The command line"},
"workdir":{"type":"string","description":"Directory to run in, relative to the working directory (default .). Use this instead of starting the command with cd"},
"timeout_seconds":{"type":"integer","description":"Kill the command after this many seconds (default from config)"},
"background":{"type":"boolean","description":"Start it as a background job and return its id at once, for servers, watchers and long builds (default false)"}
},"required":["command"]}`

type shellArgs struct {
	Command        string `json:"command"`
	Workdir        string `json:"workdir"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	Background     bool   `json:"background"`
}

// readOnlyShellTool is shell for explore subagents: it runs only commands
// whose every part is on the built-in read-only list (and that no deny rule
// matches), and refuses the rest without asking anyone.
var readOnlyShellTool = Tool{
	Name: "shell",
	Description: "Run a read-only shell command with " + shellUsage() + " (ls, cat, head, grep, rg, find, git log/show/diff, ...) and return its output " +
		"and exit code. Commands that could change anything are refused.",
	Schema: shellSchema,
	Run: func(ctx context.Context, env *Env, raw json.RawMessage) Result {
		var a shellArgs
		if err := decode(raw, &a); err != nil {
			return errorf("%v", err)
		}
		if strings.TrimSpace(a.Command) == "" {
			return errorf("command is empty")
		}
		dir, err := resolve(env.Dir, a.Workdir)
		if err != nil {
			return errorf("%v", err)
		}
		ro := true
		check := CheckShell(a.Command, Rules{Shell: config.Shell{
			Deny: env.Shell.Deny, DefaultDeny: env.Shell.DefaultDeny, DefaultDenyExcept: env.Shell.DefaultDenyExcept, ReadOnly: &ro, Default: "deny",
		}})
		if check.Decision != Allow {
			return errorf("only read-only commands can run here (%s); use another command or report what you found", check.Reason)
		}
		a.Background = false
		return runShell(ctx, env, dir, a.Command, a)
	},
}

// runShell runs command in dir, already allowed, with the requested
// timeout in seconds (0: the default). With env.Jobs set, a command that
// asked for the background starts as a job at once, and one still running
// after shell.background_after moves to the background.
func runShell(ctx context.Context, env *Env, dir, command string, a shellArgs) Result {
	timeout := timeoutFor(a.TimeoutSeconds, env.Shell.Timeout, env.Shell.MaxTimeout)
	workdir := rel(env.Dir, dir)
	if a.Background {
		p, err := startProc(dir, command, nil)
		if err != nil {
			return errorf("[failed to run: %v]", err)
		}
		info, err := env.Jobs.adopt(p, env.CallID, command, workdir, false, jobTimeout(a.TimeoutSeconds, env), env.Shell.JobLimit())
		if err != nil {
			p.kill(JobCancelled, "")
			<-p.done
			return errorf("not started: %v", err)
		}
		return Result{Text: fmt.Sprintf("[started in the background as job %s; it is killed after %s. "+
			"You get a notice when it ends; use the job tool to check on it, wait for it or cancel it.]",
			info.ID, info.Timeout)}
	}

	p, err := startProc(dir, command, env.Output)
	if err != nil {
		return errorf("[failed to run: %v]", err)
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var detach <-chan time.Time
	if after := env.Shell.Detach(); env.Jobs != nil && after > 0 && after < timeout {
		t := time.NewTimer(after)
		defer t.Stop()
		detach = t.C
	}
	var stopped string
	for stopped == "" {
		select {
		case <-p.done:
			stopped = "exited"
		case <-ctx.Done():
			p.kill(JobCancelled, "")
			<-p.done
			stopped = "[interrupted]"
		case <-timer.C:
			p.kill(JobTimedOut, "")
			<-p.done
			stopped = fmt.Sprintf("[killed: timed out after %s]", timeout)
		case <-detach:
			detach = nil
			info, err := env.Jobs.adopt(p, env.CallID, command, workdir, true, jobTimeout(a.TimeoutSeconds, env), env.Shell.JobLimit())
			if err != nil {
				continue // keep it in the foreground
			}
			return Result{Text: withNewline(p.out.String()) + fmt.Sprintf(
				"[still running after %s: moved to the background as job %s; it is killed after %s. "+
					"You get a notice when it ends; use the job tool to check on it, wait for it or cancel it.]",
				env.Shell.Detach(), info.ID, info.Timeout)}
		}
	}

	text := withNewline(p.out.String())
	if stopped != "exited" {
		return Result{Text: text + stopped, IsError: true}
	}
	switch outcome, code, errText, _ := p.result(); {
	case outcome == JobFailed:
		return errorf("%s[failed to run: %s]", text, errText)
	case code != 0:
		return Result{Text: text + fmt.Sprintf("[exit code %d]", code), IsError: true}
	}
	return Result{Text: text + "[exit code 0]"}
}

// jobTimeout is how long a background job may run: the requested timeout
// (seconds), capped at shell.max_timeout, or else max_timeout.
func jobTimeout(requested int, env *Env) time.Duration {
	if requested > 0 {
		return timeoutFor(requested, env.Shell.MaxTimeout, env.Shell.MaxTimeout)
	}
	return env.Shell.MaxTimeout
}

func withNewline(s string) string {
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s
}

// RunCommand runs command with the platform shell in dir, outside any
// session: no rules, no approval, no live output. It returns the head and
// tail of the output and the exit code; exitCode is -1 and err says why
// when the command didn't exit on its own (timed out, cancelled, couldn't
// start).
func RunCommand(ctx context.Context, dir, command string, timeout time.Duration) (output string, exitCode int, err error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := shellCommand(runCtx, command)
	cmd.Dir = dir
	out := &headTail{keep: shellKeep}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return out.String(), -1, ctx.Err()
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return out.String(), -1, fmt.Errorf("timed out after %s", timeout)
	case errors.As(err, &exitErr):
		return out.String(), exitErr.ExitCode(), nil
	case err != nil:
		return out.String(), -1, err
	}
	return out.String(), 0, nil
}

// headTail keeps the first and last keep bytes written to it, counts what
// it drops in between, and passes every write to live.
type headTail struct {
	keep    int
	live    func(string)
	mu      sync.Mutex
	head    []byte
	tail    []byte
	dropped int64
}

// setLive sends later writes to live instead.
func (h *headTail) setLive(live func(string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.live = live
}

func (h *headTail) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.live != nil {
		h.live(string(p))
	}
	n := len(p)
	if room := h.keep - len(h.head); room > 0 {
		take := min(room, len(p))
		h.head = append(h.head, p[:take]...)
		p = p[take:]
	}
	if len(p) == 0 {
		return n, nil
	}
	h.tail = append(h.tail, p...)
	if over := len(h.tail) - h.keep; over > 0 {
		h.dropped += int64(over)
		h.tail = append(h.tail[:0], h.tail[over:]...)
	}
	return n, nil
}

func (h *headTail) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.dropped == 0 {
		return string(h.head) + string(h.tail)
	}
	return fmt.Sprintf("%s\n[... %d bytes omitted ...]\n%s", h.head, h.dropped, h.tail)
}
