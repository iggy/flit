package tools

import (
	"path/filepath"
	"strings"
)

// CdTarget is where one cd in a command goes.
type CdTarget struct {
	// Arg is the cd's argument after quote removal ("" for a bare cd).
	Arg string
	// Dir is the absolute directory it most likely lands in: relative
	// targets resolve against the previous cd. Empty when that's only known
	// when the command runs (a variable, ~, cd -, a bare cd, or a relative
	// cd after one of those).
	Dir string
	// Inside says the cd certainly stays in the project directory. A
	// relative cd counts only if it does from the start directory and from
	// every earlier cd's directory, since a subshell or a failed cd may
	// have kept those from taking effect.
	Inside bool
}

// CdTargets resolves each cd in cmd, in order, for a command that starts
// in start, and says which stay in project. Paths are cleaned, not checked
// against the filesystem, so symlinks aren't followed.
func CdTargets(cmd, start, project string) []CdTarget {
	parts, _, ok := ShellParts(cmd)
	if !ok {
		return nil
	}
	start, project = filepath.Clean(start), filepath.Clean(project)
	// bases are the directories the shell may be in at this point; "" is
	// one that isn't known.
	bases := []string{start}
	var out []CdTarget
	for _, p := range parts {
		if p.Name != "cd" {
			continue
		}
		args := p.Args
		for len(args) > 0 && args[0].Literal && (args[0].Value == "-L" || args[0].Value == "-P" || args[0].Value == "-e" || args[0].Value == "-@") {
			args = args[1:]
		}
		if len(args) > 0 && args[0].Literal && args[0].Value == "--" {
			args = args[1:]
		}
		var t CdTarget
		if len(args) > 0 {
			t.Arg = args[0].Value
		}
		switch {
		case len(args) == 0 || !args[0].Literal || t.Arg == "-" || strings.HasPrefix(t.Arg, "~"):
		case filepath.IsAbs(t.Arg):
			t.Dir = filepath.Clean(t.Arg)
			t.Inside = within(project, t.Dir)
		default:
			last := bases[len(bases)-1]
			if last != "" {
				t.Dir = filepath.Join(last, t.Arg)
			}
			t.Inside = true
			for _, b := range bases {
				if b == "" || !within(project, filepath.Join(b, t.Arg)) {
					t.Inside = false
					break
				}
			}
		}
		out = append(out, t)
		bases = append(bases, t.Dir)
	}
	return out
}

// Within reports whether p is dir or inside it, by path alone.
func Within(dir, p string) bool {
	return within(filepath.Clean(dir), filepath.Clean(p))
}
