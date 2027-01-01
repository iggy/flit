//go:build !windows

package tools

import (
	"os/exec"
	"strings"
	"testing"
)

func TestShellIsBashWhenAvailable(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	env := newEnv(t)
	env.Shell.Default = "allow"
	r := run(t, env, "shell", map[string]any{"command": `a=(x y); [[ ${a[1]} == y ]] && echo "${BASH_VERSION:+bash}"`})
	if r.IsError || !strings.HasPrefix(r.Text, "bash\n") {
		t.Fatalf("shell = %+v", r)
	}
	for _, set := range [][]Tool{{shellTool}, {readOnlyShellTool}, WithJobs([]Tool{shellTool})} {
		if !strings.Contains(set[0].Description, "bash -c") {
			t.Errorf("description doesn't name bash: %s", set[0].Description)
		}
	}
}
