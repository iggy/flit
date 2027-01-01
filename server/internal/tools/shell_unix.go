//go:build !windows

package tools

import (
	"context"
	"os/exec"
	"sync"
	"syscall"
)

// shellPath is the shell commands run with: bash when it is on the PATH,
// because models write bash, else /bin/sh (dash, BusyBox, ...). LookPath
// fails for a bash found through a relative PATH entry, so a project can't
// supply its own.
var shellPath = sync.OnceValue(func() string {
	if p, err := exec.LookPath("bash"); err == nil {
		return p
	}
	return "/bin/sh"
})

// ShellName is how the shell tool runs a command: "bash -c" or "sh -c".
func ShellName() string {
	if shellPath() == "/bin/sh" {
		return "sh -c"
	}
	return "bash -c"
}

// shellUsage names the shell for the agent's model.
func shellUsage() string {
	if shellPath() == "/bin/sh" {
		return "sh -c; bash is not installed, so stick to POSIX syntax"
	}
	return ShellName()
}

// shellCommand runs command with shellPath in its own process group, so cancelling
// kills everything it started, not just the shell.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, shellPath(), "-c", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return cmd
}
