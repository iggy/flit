package tools

import (
	"path"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// This file holds flit's built-in shell lists: the default deny list,
// which refuses the catastrophic (sudo, rm -rf /, curl | sh, ...) even in
// yolo mode, and the always-ask list, which keeps destructive but routine
// commands (git reset --hard, ...) away from the safety check model.
//
// Unlike shell.deny patterns, which match the command as written, these
// match the parsed command: the program's basename after quote removal,
// seen through wrappers (env, nohup, nice, timeout, time, command, exec,
// xargs, sudo, find -exec and sh/bash -c '<literal>'), with flags compared
// as sets (-rf, -fr, -r -f and --recursive --force are the same). Still
// best effort, not a sandbox.

// builtinRule is one entry of a built-in list.
type builtinRule struct {
	// id names the entry (shell.default_deny_except takes it).
	id string
	// what says what the entry matched, and hint what to do instead.
	what, hint string
	// call matches one invocation; scan, if set, matches the whole
	// command instead.
	call func(c call) bool
	scan func(s *scanned) bool
}

// DefaultDenyRules are the ids of the built-in deny list, in order (they
// must equal config.DefaultDenyIDs).
func DefaultDenyRules() []string {
	ids := make([]string, len(defaultDeny))
	for i, r := range defaultDeny {
		ids[i] = r.id
	}
	return ids
}

var defaultDeny = []builtinRule{
	{id: "sudo", what: "runs a command as another user (sudo, doas)",
		hint: "do it without elevated rights, or ask the user to run it",
		call: func(c call) bool { return c.name == "sudo" || c.name == "doas" }},
	{id: "rm-root", what: "recursively deletes / or the home directory",
		hint: "delete only specific paths inside the project",
		call: rmRoot},
	{id: "pipe-to-shell", what: "pipes a download into a shell",
		hint: "download the script to a file in the project so the user can read it first, or ask the user",
		scan: func(s *scanned) bool { return s.pipeToShell }},
	{id: "force-push", what: "force-pushes with git (--force, -f or a +refspec)",
		hint: "push without force, or ask the user to force-push",
		call: forcePush},
	{id: "chmod-root", what: "recursively changes permissions of /",
		hint: "change permissions of specific paths inside the project",
		call: chmodRoot},
	{id: "fork-bomb", what: "is a fork bomb",
		hint: "don't",
		scan: func(s *scanned) bool { return s.forkBomb }},
	{id: "publish", what: "publishes or deploys (a package registry, image registry, release or hosting service)",
		hint: "ask the user to publish or deploy it themselves",
		call: publish},
	{id: "credentials", what: "touches credential files (~/.ssh, ~/.aws, .netrc, ...)",
		hint: "don't read credentials; ask the user if access is needed",
		scan: func(s *scanned) bool { return s.credentials }},
	{id: "find-root", what: "walks the whole filesystem (find /)",
		hint: "search inside the project instead, or use rg or fd there",
		call: findRoot},
}

var alwaysAsk = []builtinRule{
	{id: "git-reset-hard", what: "git reset --hard can destroy uncommitted work",
		call: gitCall("reset", func(o opts) bool { return o.long["hard"] })},
	{id: "git-clean", what: "git clean -f deletes untracked files",
		call: gitCall("clean", func(o opts) bool { return o.short['f'] || o.long["force"] })},
	{id: "git-checkout-discard", what: "git checkout of paths discards uncommitted changes to them",
		call: gitCall("checkout", func(o opts) bool {
			return o.dashDash || o.short['f'] || o.long["force"] || slices.ContainsFunc(o.operands, func(a string) bool { return a == "." })
		})},
	{id: "git-restore", what: "git restore of the working tree discards uncommitted changes",
		call: gitCall("restore", func(o opts) bool {
			staged := o.short['S'] || o.long["staged"]
			worktree := o.short['W'] || o.long["worktree"]
			return !staged || worktree
		})},
	{id: "git-stash-drop", what: "git stash drop/clear deletes stashed work",
		call: func(c call) bool {
			sub, rest := gitSub(c)
			return sub == "stash" && len(rest) > 0 && (rest[0].val == "drop" || rest[0].val == "clear")
		}},
	{id: "git-push-force-with-lease", what: "git push --force-with-lease rewrites the remote branch",
		call: gitCall("push", func(o opts) bool { return o.long["force-with-lease"] })},
	{id: "git-branch-force-delete", what: "git branch -D deletes a branch even if it isn't merged",
		call: gitCall("branch", func(o opts) bool {
			del := o.short['d'] || o.long["delete"]
			force := o.short['f'] || o.long["force"]
			return o.short['D'] || del && force
		})},
}

// builtinCheck is what the built-in lists say about a command.
type builtinCheck struct {
	// deny is the default deny entry that matched, if any.
	deny *builtinRule
	// ask is the always-ask entry that matched, if any.
	ask *builtinRule
	// opaque says why the command can't be judged from its text, if it
	// can't.
	opaque string
}

// checkBuiltin runs the built-in lists over cmd. except are default deny
// ids that are switched off; denyOn is shell.default_deny.
func checkBuiltin(cmd string, denyOn bool, except []string) builtinCheck {
	s := scan(cmd, 0)
	var b builtinCheck
	b.opaque = s.opaque
	match := func(r *builtinRule) bool {
		if r.scan != nil {
			return r.scan(s)
		}
		return slices.ContainsFunc(s.calls, r.call)
	}
	if denyOn {
		for i := range defaultDeny {
			if r := &defaultDeny[i]; !slices.Contains(except, r.id) && match(r) {
				b.deny = r
				break
			}
		}
	}
	for i := range alwaysAsk {
		if r := &alwaysAsk[i]; match(r) {
			b.ask = r
			break
		}
	}
	return b
}

// alwaysAskIn is the built-in always-ask entry src matches, if any.
func alwaysAskIn(src string) *builtinRule {
	s := scan(src, 0)
	for i := range alwaysAsk {
		if r := &alwaysAsk[i]; slices.ContainsFunc(s.calls, r.call) {
			return r
		}
	}
	return nil
}

// call is one program invocation in a command.
type call struct {
	// name is the program's basename after quote removal.
	name string
	args []arg
}

// scanned is everything the built-in lists look at in a command.
type scanned struct {
	calls       []call
	pipeToShell bool
	forkBomb    bool
	credentials bool
	// opaque is the first reason the command can't be judged from its
	// text (see Check.Opaque).
	opaque string
}

// maxScanDepth bounds how deep sh -c '...' is parsed.
const maxScanDepth = 5

var shells = []string{"sh", "bash", "zsh", "dash", "ksh", "ash", "fish", "mksh"}

// scan parses src and collects its invocations, wrappers seen through.
func scan(src string, depth int) *scanned {
	s := &scanned{}
	s.add(src, depth)
	return s
}

func (s *scanned) setOpaque(reason string) {
	if s.opaque == "" {
		s.opaque = reason
	}
}

// add scans src into s.
func (s *scanned) add(src string, depth int) {
	if depth > maxScanDepth {
		s.setOpaque("nests shells too deeply")
		return
	}
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(src), "")
	if err != nil {
		s.setOpaque("could not parse the command")
		// Best effort: still look at each part the parser might read.
		for _, part := range fallbackSplit.Split(src, -1) {
			if part = strings.TrimSpace(part); part != "" && part != src {
				if f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(part), ""); err == nil {
					s.walk(f, depth)
				}
			}
		}
		return
	}
	s.walk(f, depth)
}

func (s *scanned) walk(node syntax.Node, depth int) {
	syntax.Walk(node, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CallExpr:
			calls := s.unwrap(n, depth)
			s.calls = append(s.calls, calls...)
			// bash <(curl ...), sh -c "$(curl ...)", eval "$(wget ...)"
			if slices.ContainsFunc(calls, func(c call) bool { return runsScript(c.name) }) && downloads(n) {
				s.pipeToShell = true
			}
			for _, w := range n.Args[min(1, len(n.Args)):] {
				if credentialWord(w) {
					s.credentials = true
				}
			}
		case *syntax.Redirect:
			if n.Word != nil && credentialWord(n.Word) {
				s.credentials = true
			}
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				s.checkPipe(n, depth)
			}
		case *syntax.FuncDecl:
			if n.Name != nil && n.Body != nil && countCalls(n.Body, n.Name.Value) >= 2 {
				s.forkBomb = true
			}
		}
		return true
	})
}

// checkPipe sets pipeToShell when a stage that downloads (curl, wget)
// feeds a later stage that is a shell.
func (s *scanned) checkPipe(b *syntax.BinaryCmd, depth int) {
	var stages []*syntax.Stmt
	var flatten func(st *syntax.Stmt)
	flatten = func(st *syntax.Stmt) {
		if bc, ok := st.Cmd.(*syntax.BinaryCmd); ok && (bc.Op == syntax.Pipe || bc.Op == syntax.PipeAll) {
			flatten(bc.X)
			flatten(bc.Y)
			return
		}
		stages = append(stages, st)
	}
	flatten(b.X)
	flatten(b.Y)
	download := false
	for _, st := range stages {
		inner := &scanned{}
		inner.walk(st, depth)
		if download && slices.ContainsFunc(inner.calls, readsStdin) {
			s.pipeToShell = true
		}
		if slices.ContainsFunc(inner.calls, func(c call) bool { return c.name == "curl" || c.name == "wget" }) {
			download = true
		}
	}
}

// readsStdin reports whether c is a shell that runs its standard input as
// a script (no -c script, no script file).
func readsStdin(c call) bool {
	if !slices.Contains(shells, c.name) {
		return false
	}
	for _, a := range c.args {
		if a.val == "-" || a.val == "--" {
			return true
		}
		if !strings.HasPrefix(a.val, "-") && !strings.HasPrefix(a.val, "+") {
			return false // a script file
		}
		if !strings.HasPrefix(a.val, "--") && strings.Contains(a.val, "c") {
			return false
		}
	}
	return true
}

// runsScript reports whether a program runs text it is given as a script.
func runsScript(name string) bool {
	return slices.Contains(shells, name) || name == "eval" || name == "source" || name == "."
}

// downloads reports whether n has a command or process substitution that
// runs curl or wget.
func downloads(n *syntax.CallExpr) bool {
	found := false
	syntax.Walk(n, func(m syntax.Node) bool {
		switch m := m.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			syntax.Walk(m, func(k syntax.Node) bool {
				if c, ok := k.(*syntax.CallExpr); ok && len(c.Args) > 0 {
					if v := wordValue(c.Args[0]); v.lit && (path.Base(v.val) == "curl" || path.Base(v.val) == "wget") {
						found = true
					}
				}
				return !found
			})
		}
		return !found
	})
	return found
}

// countCalls counts calls of name in node.
func countCalls(node syntax.Node, name string) int {
	n := 0
	syntax.Walk(node, func(m syntax.Node) bool {
		if c, ok := m.(*syntax.CallExpr); ok && len(c.Args) > 0 {
			if v := wordValue(c.Args[0]); v.lit && v.val == name {
				n++
			}
		}
		return true
	})
	return n
}

// unwrap returns the invocation n makes and those its wrappers make in
// turn: env nohup sudo rm -rf / is env, nohup, sudo and rm.
func (s *scanned) unwrap(n *syntax.CallExpr, depth int) []call {
	if len(n.Args) == 0 {
		return nil
	}
	first := wordValue(n.Args[0])
	if !first.lit || first.val == "" {
		s.setOpaque("the program name is only known when it runs")
		return nil
	}
	args := make([]arg, 0, len(n.Args)-1)
	for _, w := range n.Args[1:] {
		args = append(args, wordValue(w))
	}
	var out []call
	c := call{name: path.Base(first.val), args: args}
	for range 16 {
		out = append(out, c)
		next, ok := s.inner(c, depth)
		if !ok {
			break
		}
		c = next
	}
	return out
}

// inner is the invocation wrapper c runs, if c is a wrapper.
func (s *scanned) inner(c call, depth int) (call, bool) {
	a := c.args
	switch c.name {
	case "eval":
		s.setOpaque("uses eval")
		return call{}, false
	case "env":
		a = skipOpts(a, "uChdirS", []string{"unset", "chdir", "split-string"}, func(o, v string) {
			if o == "S" || o == "split-string" {
				s.add(v, depth+1)
			}
		})
		for len(a) > 0 && a[0].lit && strings.Contains(a[0].val, "=") && !strings.HasPrefix(a[0].val, "=") {
			a = a[1:]
		}
	case "nohup":
	case "nice":
		a = skipOpts(a, "n", []string{"adjustment"}, nil)
		if len(a) > 0 && strings.HasPrefix(a[0].val, "-") && strings.Trim(a[0].val[1:], "0123456789") == "" {
			a = a[1:] // nice -10 cmd
		}
	case "timeout":
		a = skipOpts(a, "sk", []string{"signal", "kill-after"}, nil)
		if len(a) == 0 {
			return call{}, false
		}
		a = a[1:] // the duration
	case "time":
		a = skipOpts(a, "fo", []string{"format", "output"}, nil)
	case "command":
		rest := skipOpts(a, "", nil, nil)
		for _, o := range a[:len(a)-len(rest)] {
			if strings.ContainsAny(o.val, "vV") {
				return call{}, false // command -v only looks the program up
			}
		}
		a = rest
	case "exec":
		a = skipOpts(a, "a", nil, nil)
	case "sudo":
		a = skipOpts(a, "ugCDhprtUTc", []string{"user", "group", "close-from", "chdir", "host", "prompt", "role", "type", "other-user", "command-timeout"}, nil)
	case "doas":
		a = skipOpts(a, "uC", nil, nil)
	case "xargs":
		a = skipOpts(a, "IinPLlsdEea", []string{"replace", "max-args", "max-procs", "max-lines", "max-chars", "delimiter", "eof", "arg-file", "process-slot-var"}, nil)
		if len(a) == 0 {
			return call{name: "echo"}, true
		}
	case "find":
		// find ... -exec cmd args ; and -execdir, -ok, -okdir
		for i, x := range a {
			if x.lit && (x.val == "-exec" || x.val == "-execdir" || x.val == "-ok" || x.val == "-okdir") {
				rest := a[i+1:]
				for j, y := range rest {
					if y.lit && (y.val == ";" || y.val == "+") {
						rest = rest[:j]
						break
					}
				}
				a = rest
				goto program
			}
		}
		return call{}, false
	default:
		if slices.Contains(shells, c.name) {
			return call{}, s.shellScript(a, depth)
		}
		return call{}, false
	}
program:
	if len(a) == 0 {
		return call{}, false
	}
	if !a[0].lit || a[0].val == "" {
		s.setOpaque("the program name is only known when it runs")
		return call{}, false
	}
	return call{name: path.Base(a[0].val), args: a[1:]}, true
}

// shellScript scans the script of sh -c '<script>'. It always reports
// false: the script's own invocations are added to s directly.
func (s *scanned) shellScript(a []arg, depth int) bool {
	for i, x := range a {
		if !strings.HasPrefix(x.val, "-") || x.val == "-" || x.val == "--" {
			return false // a script file or stdin: not -c
		}
		if !strings.HasPrefix(x.val, "--") && strings.Contains(x.val, "c") {
			if i+1 >= len(a) {
				return false
			}
			if script := a[i+1]; script.lit {
				s.add(script.val, depth+1)
			} else {
				s.setOpaque("runs a shell script that is only known when it runs")
			}
			return false
		}
		if x.val == "-o" || x.val == "+o" {
			// -o option takes a value; skipping it is close enough.
			continue
		}
	}
	return false
}

// skipOpts drops the leading options of a wrapper. short lists the short
// options that take a value, long the long ones; seen, if set, gets each
// option that took a value. It stops at the first non-option or after --.
func skipOpts(a []arg, short string, long []string, seen func(opt, val string)) []arg {
	for len(a) > 0 {
		v := a[0].val
		switch {
		case v == "--":
			return a[1:]
		case strings.HasPrefix(v, "--"):
			name, val, hasVal := strings.Cut(v[2:], "=")
			a = a[1:]
			if slices.Contains(long, name) && !hasVal && len(a) > 0 {
				val, a = a[0].val, a[1:]
			}
			if seen != nil && slices.Contains(long, name) {
				seen(name, val)
			}
		case strings.HasPrefix(v, "-") && len(v) > 1:
			a = a[1:]
			for i := 1; i < len(v); i++ {
				if strings.IndexByte(short, v[i]) >= 0 {
					val := v[i+1:]
					if val == "" && len(a) > 0 {
						val, a = a[0].val, a[1:]
					}
					if seen != nil {
						seen(string(v[i]), val)
					}
					break
				}
			}
		default:
			return a
		}
	}
	return a
}

// opts are a command's arguments sorted into flags and operands.
type opts struct {
	short    map[byte]bool
	long     map[string]bool
	operands []string
	dashDash bool
}

// parseOpts sorts args into short flags (clusters split: -rf is r and f),
// long flags (--name or --name=value, by name) and operands. Options after
// -- are operands.
func parseOpts(args []arg) opts {
	o := opts{short: map[byte]bool{}, long: map[string]bool{}}
	for _, x := range args {
		v := x.val
		switch {
		case o.dashDash:
			o.operands = append(o.operands, v)
		case v == "--":
			o.dashDash = true
		case strings.HasPrefix(v, "--"):
			name, _, _ := strings.Cut(v[2:], "=")
			o.long[name] = true
		case strings.HasPrefix(v, "-") && len(v) > 1:
			for i := 1; i < len(v); i++ {
				o.short[v[i]] = true
			}
		default:
			o.operands = append(o.operands, v)
		}
	}
	return o
}

// gitSub is git's subcommand and its arguments, after git's own options
// (-C dir, -c key=value, --git-dir=..., --no-pager, ...).
func gitSub(c call) (string, []arg) {
	if c.name != "git" {
		return "", nil
	}
	a := c.args
	for len(a) > 0 && strings.HasPrefix(a[0].val, "-") {
		v := a[0].val
		a = a[1:]
		switch v {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--super-prefix", "--exec-path":
			if len(a) > 0 && v != "--exec-path" {
				a = a[1:]
			}
		}
	}
	if len(a) == 0 {
		return "", nil
	}
	return a[0].val, a[1:]
}

// gitCall matches git <sub> whose options satisfy f.
func gitCall(sub string, f func(opts) bool) func(call) bool {
	return func(c call) bool {
		s, rest := gitSub(c)
		return s == sub && f(parseOpts(rest))
	}
}

func recursive(o opts) bool { return o.short['r'] || o.short['R'] || o.long["recursive"] }

// rootOrHome reports whether an operand is /, the home directory or
// everything in either.
func rootOrHome(a arg, raw string) bool {
	for _, v := range []string{a.val, raw} {
		if v == "" {
			continue
		}
		p := path.Clean(v)
		switch p {
		case "/", "/*", "~", "~/*", "$HOME", "${HOME}", "$HOME/*", "${HOME}/*":
			return true
		}
	}
	return false
}

func rmRoot(c call) bool {
	if c.name != "rm" {
		return false
	}
	o := parseOpts(c.args)
	if !recursive(o) {
		return false
	}
	for _, x := range c.args {
		if !strings.HasPrefix(x.val, "-") && rootOrHome(x, x.raw) {
			return true
		}
	}
	return false
}

func chmodRoot(c call) bool {
	if c.name != "chmod" {
		return false
	}
	o := parseOpts(c.args)
	if !o.short['R'] && !o.long["recursive"] {
		return false
	}
	return slices.ContainsFunc(o.operands, func(v string) bool { p := path.Clean(v); return p == "/" || p == "/*" })
}

func forcePush(c call) bool {
	sub, rest := gitSub(c)
	if sub != "push" {
		return false
	}
	o := parseOpts(rest)
	return o.short['f'] || o.long["force"] || slices.ContainsFunc(o.operands, func(v string) bool { return strings.HasPrefix(v, "+") })
}

func findRoot(c call) bool {
	if c.name != "find" {
		return false
	}
	a := c.args
	// Leading -H, -L, -P, -O3, -D opts.
	for len(a) > 0 && strings.HasPrefix(a[0].val, "-") {
		switch v := a[0].val; {
		case v == "-H" || v == "-L" || v == "-P" || strings.HasPrefix(v, "-O"):
			a = a[1:]
		case v == "-D" && len(a) > 1:
			a = a[2:]
		default:
			return false // the expression starts; no paths
		}
	}
	for _, x := range a {
		if strings.HasPrefix(x.val, "-") || x.val == "(" || x.val == "!" {
			break
		}
		if p := path.Clean(x.val); p == "/" || p == "/*" {
			return true
		}
	}
	return false
}

// publishers are commands that publish or deploy: program, then the
// subcommand words that must follow (after options).
var publishers = [][]string{
	{"npm", "publish"}, {"yarn", "publish"}, {"pnpm", "publish"}, {"bun", "publish"},
	{"cargo", "publish"}, {"twine", "upload"}, {"gem", "push"}, {"poetry", "publish"},
	{"dart", "pub", "publish"}, {"flutter", "pub", "publish"}, {"uv", "publish"}, {"hatch", "publish"},
	{"docker", "push"}, {"podman", "push"}, {"docker", "image", "push"},
	{"gh", "release", "create"},
	{"firebase", "deploy"}, {"netlify", "deploy"}, {"vercel", "deploy"}, {"fly", "deploy"}, {"flyctl", "deploy"},
	{"wrangler", "deploy"}, {"wrangler", "publish"},
}

func publish(c call) bool {
	if c.name == "vercel" && slices.ContainsFunc(c.args, func(a arg) bool { return a.val == "--prod" }) {
		return true
	}
	words := parseOpts(c.args).operands
	for _, p := range publishers {
		if p[0] == c.name && len(words) >= len(p)-1 && slices.Equal(words[:len(p)-1], p[1:]) {
			return true
		}
	}
	return false
}

// credentialWord reports whether w names a credential file or directory:
// ~/.ssh, ~/.aws, ~/.gnupg, .netrc, .git-credentials, ... Words with
// spaces (messages, not paths) are left alone.
func credentialWord(w *syntax.Word) bool {
	p := pathText(w)
	if p == "" || strings.ContainsAny(p, " \t\n") {
		return false
	}
	// --key=~/.ssh/id: look at the value.
	if _, v, ok := strings.Cut(p, "="); ok && strings.HasPrefix(p, "-") {
		p = v
	}
	parts := strings.Split(p, "/")
	for i, part := range parts {
		switch part {
		case ".ssh", ".aws", ".gnupg":
			return true
		case ".netrc", ".git-credentials":
			return true
		case ".npmrc", ".pypirc":
			if i > 0 && home(parts[0]) {
				return true
			}
		}
	}
	for _, suffix := range []string{".docker/config.json", ".kube/config", ".config/gh/hosts.yml", "gcloud/credentials.db", "application_default_credentials.json"} {
		if strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

// home reports whether a path's first element is the home directory.
func home(first string) bool { return first == "~" || first == "$HOME" || first == "${HOME}" }

// pathText is w with quotes removed, ~ and $HOME kept as written and
// other expansions shown as $ (so .ssh in $DIR/.ssh still shows).
func pathText(w *syntax.Word) string {
	var b strings.Builder
	var parts func([]syntax.WordPart)
	parts = func(ps []syntax.WordPart) {
		for _, part := range ps {
			switch part := part.(type) {
			case *syntax.Lit:
				b.WriteString(part.Value)
			case *syntax.SglQuoted:
				b.WriteString(part.Value)
			case *syntax.DblQuoted:
				parts(part.Parts)
			case *syntax.ParamExp:
				if part.Param != nil && part.Param.Value == "HOME" && part.Exp == nil && part.Repl == nil && part.Index == nil && !part.Length {
					b.WriteString("$HOME")
				} else {
					b.WriteString("$")
				}
			default:
				b.WriteString("$")
			}
		}
	}
	parts(w.Parts)
	return b.String()
}
