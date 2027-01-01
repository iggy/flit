//go:build windows

package tools

import (
	"context"
	"os/exec"
)

// ShellName is how the shell tool runs a command.
func ShellName() string { return "cmd /C" }

// shellUsage names the shell for the agent's model.
func shellUsage() string { return ShellName() }

// shellCommand runs command with cmd.exe. Cancelling kills cmd.exe; child
// processes it started may outlive it (no job object yet).
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "cmd", "/C", command)
}
