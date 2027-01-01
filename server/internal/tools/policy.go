package tools

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/iggy/flit/server/internal/config"
)

// Decision is what the shell rules say about a command.
type Decision int

const (
	Allow Decision = iota
	Ask
	Deny
)

func (d Decision) String() string {
	return [...]string{"allow", "ask", "deny"}[d]
}

// Rules are everything that decides whether a shell command runs.
type Rules struct {
	Shell config.Shell
	// Session are the patterns the user allowed for the rest of the
	// session (see Check.Patterns).
	Session []string
	// Yolo runs every command that no deny rule matches.
	Yolo bool
}

// Check is what the rules say about one command, and why.
type Check struct {
	Decision Decision
	// Reason says why, in a few words: the deny rule that matched, what
	// keeps the command from being auto-allowed, or the parts no rule
	// covers.
	Reason string
	// Patterns is what "allow for this session" would add: one per part of
	// the command that isn't already allowed. Empty when it can't be
	// offered (redirection to a file, command substitution, ...).
	Patterns []string
	// Opaque says the command can't be judged from its text (it doesn't
	// parse, the program name is only known when it runs, eval, sh -c
	// with a script built at run time), so the safety check model isn't
	// asked about it. Only set with Ask.
	Opaque bool
	// AlwaysAsk says the command matched the always-ask list (flit's
	// built-in one or shell.always_ask), so the safety check model isn't
	// asked about it. Only set with Ask.
	AlwaysAsk bool
}

// SkipAssess reports whether the safety check model must not rate the
// command, and why.
func (c Check) SkipAssess() (string, bool) {
	switch {
	case c.Decision != Ask:
		return "", false
	case c.Opaque, c.AlwaysAsk:
		return c.Reason, true
	}
	return "", false
}

// fallbackSplit separates the parts of a command the parser can't read,
// so deny rules still see each part.
var fallbackSplit = regexp.MustCompile("&&|\\|\\||[;&|\\n`]|\\$\\(")

// CheckShell applies the rules to cmd.
//
// The command is parsed as a shell script and split into its simple
// commands (the parts of chains, pipes, loops and conditionals). Deny
// patterns are checked against the whole command and every part, and deny
// always wins. Otherwise the command runs without asking when every part is
// allowed: by an allow pattern, by the built-in read-only list (see
// shell.read_only), or by an "allow for this session" pattern. Command and
// process substitution, redirection to a file, function definitions and
// other constructs the rules can't see through always fall to
// shell.default.
//
// These rules are a convenience to avoid prompts, not a sandbox.
func CheckShell(cmd string, r Rules) Check {
	cmd = strings.TrimSpace(cmd)
	p := parseShell(cmd)

	texts := []string{cmd}
	for _, part := range fallbackSplit.Split(cmd, -1) {
		texts = append(texts, strings.TrimSpace(part))
	}
	for _, s := range p.segments {
		texts = append(texts, s.text, s.full)
	}
	for _, pat := range r.Shell.Deny {
		for _, t := range texts {
			if t != "" && globMatch(pat, t) {
				return Check{Decision: Deny, Reason: fmt.Sprintf("denied by shell.deny rule %q", pat)}
			}
		}
	}
	b := checkBuiltin(cmd, r.Shell.DefaultDenyEnabled(), r.Shell.DefaultDenyExcept)
	if b.deny != nil {
		return Check{Decision: Deny, Reason: fmt.Sprintf("denied by flit's built-in default %q: the command %s; %s", b.deny.id, b.deny.what, b.deny.hint)}
	}
	if r.Yolo {
		return Check{Decision: Allow, Reason: "yolo mode"}
	}

	fallback := func(reason string, patterns []string) Check {
		switch r.Shell.Default {
		case "allow":
			return Check{Decision: Allow, Reason: "shell.default is allow"}
		case "deny":
			return Check{Decision: Deny, Reason: reason + "; shell.default is deny"}
		}
		return Check{Decision: Ask, Reason: reason, Patterns: patterns}
	}
	// ask marks an Ask that the safety check model must not rate.
	ask := func(c Check, uncovered []segment) Check {
		if c.Decision != Ask {
			return c
		}
		if b.opaque != "" {
			c.Opaque = true
			c.Reason = "not rated by the safety check: " + b.opaque
			return c
		}
		builtin := b.ask
		if uncovered != nil {
			// Only the parts no rule allows: allowing one is how the
			// user stops being asked about it.
			builtin = nil
			for _, s := range uncovered {
				if builtin = alwaysAskIn(s.full); builtin != nil {
					break
				}
			}
		}
		if builtin != nil {
			c.AlwaysAsk = true
			c.Reason = "always asked: " + builtin.what
			return c
		}
		for _, pat := range r.Shell.AlwaysAsk {
			for _, s := range uncovered {
				if globMatch(pat, s.text) || globMatch(pat, s.full) {
					c.AlwaysAsk = true
					c.Reason = fmt.Sprintf("always asked: shell.always_ask rule %q", pat)
					return c
				}
			}
			if len(uncovered) == 0 && slices.ContainsFunc(texts, func(t string) bool { return t != "" && globMatch(pat, t) }) {
				c.AlwaysAsk = true
				c.Reason = fmt.Sprintf("always asked: shell.always_ask rule %q", pat)
				return c
			}
		}
		return c
	}
	if p.unsafe != "" {
		return ask(fallback(p.unsafe, nil), nil)
	}

	var uncovered, patterns []string
	var uncoveredSegs []segment
	for _, s := range p.segments {
		if segmentAllowed(s, r) {
			continue
		}
		uncovered = append(uncovered, s.text)
		uncoveredSegs = append(uncoveredSegs, s)
		if pat := s.sessionPattern(); !slices.Contains(patterns, pat) {
			patterns = append(patterns, pat)
		}
	}
	if len(uncovered) == 0 {
		return Check{Decision: Allow, Reason: "every part is allowed"}
	}
	return ask(fallback("not allowed by any rule: "+strings.Join(uncovered, "; "), patterns), uncoveredSegs)
}

// ShellDecision is CheckShell(cmd, Rules{Shell: sh}).Decision.
func ShellDecision(cmd string, sh config.Shell) Decision {
	return CheckShell(cmd, Rules{Shell: sh}).Decision
}

func segmentAllowed(s segment, r Rules) bool {
	if s.name == "cd" {
		return true
	}
	for _, pat := range r.Shell.Allow {
		if globMatch(pat, s.text) || globMatch(pat, s.full) {
			return true
		}
	}
	if r.Shell.ReadOnlyEnabled() && readOnly(s.name, s.args) {
		return true
	}
	return slices.Contains(r.Session, s.sessionPattern())
}

// globMatch matches s against pattern, where "*" matches any run of
// characters (including none) and everything else is literal.
func globMatch(pattern, s string) bool {
	parts := strings.Split(strings.TrimSpace(pattern), "*")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	re, err := regexp.Compile("(?s)^" + strings.Join(parts, ".*") + "$")
	return err == nil && re.MatchString(s)
}

// segment is one simple command: a program and its arguments.
type segment struct {
	// text is the command as written, without leading FOO=bar
	// assignments; full includes them.
	text, full string
	name       string
	args       []arg
	// assigns are the FOO=bar prefixes; masked is ShellPart.Masked.
	assigns []ShellAssign
	masked  bool
}

// arg is one argument after quote removal. lit is false when its value is
// only known when the command runs (it expands a variable, an unquoted glob
// or braces). lead is true when it starts with such an expansion, split when
// it may become several arguments.
type arg struct {
	val              string
	lit, lead, split bool
	// raw is the word with quotes removed but expansions kept as written
	// ($HOME, $X); see pathText.
	raw string
}

var subcommand = regexp.MustCompile(`^[a-z][a-z0-9:_-]*$`)

// sessionPattern is what "allow for this session" allows for s: its
// program plus subcommand (e.g. "go test *", "git status *"), or just the
// program when the second word isn't a subcommand ("ls *").
func (s segment) sessionPattern() string {
	key := s.name
	if len(s.args) > 0 && s.args[0].lit && subcommand.MatchString(s.args[0].val) {
		key += " " + s.args[0].val
	}
	return key + " *"
}

// parsed is a command split into its simple commands, plus the first
// reason, if any, that it can't be auto-allowed whatever its parts are.
type parsed struct {
	segments []segment
	unsafe   string
	// exports are the variables set for the whole command: export FOO=bar
	// and FOO=bar on its own.
	exports []ShellAssign
	// failed says the command could not be parsed at all.
	failed bool
}

// dangerousEnv are variables that change what a command runs or loads, so
// FOO=bar prefixes setting them are never auto-allowed. RANDOM and the rest
// of its line are bash integers: it evaluates what they are set to.
var dangerousEnv = regexp.MustCompile(`^(PATH|IFS|ENV|BASH_.*|PS4|PROMPT_COMMAND|SHELLOPTS|BASHOPTS|` +
	`RANDOM|SRANDOM|SECONDS|OPTIND|HISTCMD|LINENO|` +
	`PAGER|EDITOR|VISUAL|LESSOPEN|LESSCLOSE|PERL5OPT|PYTHONSTARTUP|NODE_OPTIONS|(LD|DYLD|GIT)_.*)$`)

func parseShell(src string) parsed {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(src), "")
	if err != nil {
		return parsed{unsafe: "could not parse the command", failed: true}
	}
	var p parsed
	unsafe := func(reason string) {
		if p.unsafe == "" {
			p.unsafe = reason
		}
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CmdSubst:
			unsafe("uses command substitution")
		case *syntax.ProcSubst:
			unsafe("uses process substitution")
		case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.CStyleLoop, *syntax.Assign, *syntax.ArrayElem,
			*syntax.ParamExp, *syntax.BinaryTest, *syntax.UnaryTest:
			if evaluates(n) {
				unsafe("uses a bash expression that can run code held in a variable or string")
			}
		case *syntax.Redirect:
			if !safeRedirect(n) {
				unsafe(fmt.Sprintf("redirects output to a file (%s)", n.Op))
			}
		}
		return true
	})
	slice := func(a, b syntax.Node) string {
		return src[a.Pos().Offset():b.End().Offset()]
	}

	assign := func(a *syntax.Assign) (ShellAssign, bool) {
		if a.Name == nil || a.Naked || a.Value == nil {
			return ShellAssign{}, false
		}
		v := wordValue(a.Value)
		return ShellAssign{Name: a.Name.Value, Value: v.val, Literal: v.lit}, true
	}

	// masked says a statement's exit status doesn't become the command's.
	var stmts func(list []*syntax.Stmt, masked bool)
	var command func(c syntax.Command, masked bool)
	stmts = func(list []*syntax.Stmt, masked bool) {
		for i, st := range list {
			if st.Coprocess {
				unsafe("starts a coprocess")
			}
			if st.Cmd != nil {
				command(st.Cmd, masked || i < len(list)-1)
			}
		}
	}
	command = func(c syntax.Command, masked bool) {
		switch c := c.(type) {
		case *syntax.CallExpr:
			for _, a := range c.Assigns {
				if a.Name == nil || dangerousEnv.MatchString(a.Name.Value) {
					unsafe("sets an environment variable that changes what runs")
				}
			}
			var assigns []ShellAssign
			for _, a := range c.Assigns {
				if v, ok := assign(a); ok {
					assigns = append(assigns, v)
				}
			}
			if len(c.Args) == 0 {
				p.exports = append(p.exports, assigns...) // FOO=bar on its own
				return
			}
			name := wordValue(c.Args[0])
			if !name.lit || name.val == "" {
				unsafe("the program name is only known when it runs")
				return
			}
			s := segment{text: slice(c.Args[0], c.Args[len(c.Args)-1]), full: slice(c, c), name: name.val, masked: masked, assigns: assigns}
			for _, w := range c.Args[1:] {
				s.args = append(s.args, wordValue(w))
			}
			p.segments = append(p.segments, s)
		case *syntax.BinaryCmd:
			switch c.Op {
			case syntax.OrStmt:
				stmts([]*syntax.Stmt{c.X}, true)
				stmts([]*syntax.Stmt{c.Y}, true)
			case syntax.Pipe, syntax.PipeAll:
				stmts([]*syntax.Stmt{c.X}, true)
				stmts([]*syntax.Stmt{c.Y}, masked)
			default:
				// && : both must succeed for the command to.
				stmts([]*syntax.Stmt{c.X}, masked)
				stmts([]*syntax.Stmt{c.Y}, masked)
			}
		case *syntax.Block:
			stmts(c.Stmts, masked)
		case *syntax.Subshell:
			stmts(c.Stmts, masked)
		case *syntax.IfClause:
			for ; c != nil; c = c.Else {
				stmts(c.Cond, true)
				stmts(c.Then, true)
			}
		case *syntax.WhileClause:
			stmts(c.Cond, true)
			stmts(c.Do, true)
		case *syntax.ForClause:
			if it, ok := c.Loop.(*syntax.WordIter); ok && dangerousEnv.MatchString(it.Name.Value) {
				unsafe("sets an environment variable that changes what runs")
			}
			stmts(c.Do, true)
		case *syntax.TimeClause:
			if c.Stmt != nil {
				stmts([]*syntax.Stmt{c.Stmt}, masked)
			}
		case *syntax.TestClause, *syntax.ArithmCmd:
			// [[ ... ]] and (( ... )) only compute; substitutions and
			// evaluated strings inside were caught above.
		case *syntax.FuncDecl:
			unsafe("defines a function")
		case *syntax.DeclClause:
			if c.Variant != nil && c.Variant.Value == "export" {
				for _, a := range c.Args {
					if v, ok := assign(a); ok {
						p.exports = append(p.exports, v)
					}
				}
			}
			unsafe(fmt.Sprintf("uses a shell construct flit doesn't check (%s)", strings.TrimPrefix(fmt.Sprintf("%T", c), "*syntax.")))
		default:
			unsafe(fmt.Sprintf("uses a shell construct flit doesn't check (%s)", strings.TrimPrefix(fmt.Sprintf("%T", c), "*syntax.")))
		}
	}
	stmts(f.Stmts, false)
	return p
}

// evaluates reports whether bash may run code hidden in a value n uses.
// Bash evaluates the operands of arithmetic (and array subscripts, substring
// offsets, [[ -eq ]], ...) recursively, and runs a $(...) it finds in a
// subscript on the way: x='a[$(cmd)]'; echo $((x)) runs cmd. So only
// numbers are safe there.
func evaluates(n syntax.Node) bool {
	switch n := n.(type) {
	case *syntax.ArithmExp:
		return !numeric(n.X)
	case *syntax.ArithmCmd:
		return !numeric(n.X)
	case *syntax.CStyleLoop:
		return !numeric(n.Init) || !numeric(n.Cond) || !numeric(n.Post)
	case *syntax.Assign:
		return !numeric(n.Index)
	case *syntax.ArrayElem:
		return !numeric(n.Index)
	case *syntax.ParamExp:
		if n.Excl { // ${!x}
			return true
		}
		if w, ok := n.Index.(*syntax.Word); !ok || w.Lit() != "@" && w.Lit() != "*" {
			if !numeric(n.Index) {
				return true
			}
		}
		if n.Slice != nil && (!numeric(n.Slice.Offset) || !numeric(n.Slice.Length)) {
			return true
		}
		return n.Exp != nil && n.Exp.Op == syntax.OtherParamOps // ${x@P}
	case *syntax.BinaryTest:
		switch n.Op {
		case syntax.TsEql, syntax.TsNeq, syntax.TsLeq, syntax.TsGeq, syntax.TsLss, syntax.TsGtr:
			return !numeric(n.X) || !numeric(n.Y)
		}
	case *syntax.UnaryTest:
		if n.Op == syntax.TsVarSet || n.Op == syntax.TsRefVar {
			w, ok := n.X.(*syntax.Word)
			return !ok || !shellName.MatchString(w.Lit())
		}
	}
	return false
}

var number = regexp.MustCompile(`^-?(0[xX][0-9a-fA-F]+|[0-9]+(#[0-9a-zA-Z]+)?)$`)

// numeric reports whether every operand in n, which may be nil, is a number
// or a parameter that always holds one ($?, $#, ${#x}).
func numeric(n syntax.Node) bool {
	if n == nil {
		return true
	}
	ok := true
	syntax.Walk(n, func(n syntax.Node) bool {
		w, isWord := n.(*syntax.Word)
		if !isWord {
			return true
		}
		if v := wordValue(w); !v.lit || !number.MatchString(v.val) {
			ok = ok && len(w.Parts) == 1 && numericParam(w.Parts[0])
		}
		return false
	})
	return ok
}

func numericParam(part syntax.WordPart) bool {
	p, ok := part.(*syntax.ParamExp)
	if !ok || p.Param == nil || p.Excl || p.Exp != nil || p.Slice != nil || p.Repl != nil {
		return false
	}
	return p.Length || slices.Contains([]string{"?", "#", "$", "!"}, p.Param.Value)
}

// safeRedirect reports whether r only reads, duplicates a descriptor or
// discards output: <file, here-documents, 2>&1, >/dev/null.
func safeRedirect(r *syntax.Redirect) bool {
	var target arg
	if r.Word != nil {
		target = wordValue(r.Word)
	}
	switch r.Op {
	case syntax.RdrIn:
		// Bash opens a network connection for these, even to read.
		return target.lit && !strings.HasPrefix(target.val, "/dev/tcp/") && !strings.HasPrefix(target.val, "/dev/udp/")
	case syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		return true
	case syntax.DplIn, syntax.DplOut:
		// >&2, 2>&1, >&-; but >&file writes to file.
		return target.lit && target.val != "" && (target.val == "-" || strings.Trim(target.val, "0123456789") == "")
	case syntax.RdrOut, syntax.AppOut, syntax.RdrAll, syntax.AppAll, syntax.RdrClob:
		switch target.val {
		case "/dev/null", "/dev/stdout", "/dev/stderr":
			return target.lit
		}
	}
	return false
}

// wordValue is w after quote removal. It is not lit when the value depends
// on expansion (variables, unquoted globs, braces, ~, ...).
func wordValue(w *syntax.Word) arg {
	var b strings.Builder
	a := arg{lit: true, raw: pathText(w)}
	// Braces stay in val as written, so the built-in lists still see the
	// flags in rm -{r,f}. SplitBraces changes the word it is given.
	if braces := *w; syntax.SplitBraces(&braces) {
		a.lit, a.lead, a.split = false, true, true
	}
	expands := func() {
		a.lead = a.lead || a.lit && b.Len() == 0
		a.lit = false
	}
	var parts func([]syntax.WordPart, bool)
	parts = func(ps []syntax.WordPart, quoted bool) {
		for _, part := range ps {
			switch part := part.(type) {
			case *syntax.Lit:
				v := part.Value
				if !quoted {
					if isGlob(v) {
						expands()
						a.split = true
					} else if strings.HasPrefix(v, "~") {
						expands()
					}
					v = unescape(v)
				}
				b.WriteString(v)
			case *syntax.SglQuoted:
				if part.Dollar {
					expands()
				}
				b.WriteString(part.Value)
			case *syntax.DblQuoted:
				if part.Dollar {
					expands()
				}
				parts(part.Parts, true)
			default:
				expands()
				if p, ok := part.(*syntax.ParamExp); ok {
					// "$@" and "${a[@]}" split even in quotes.
					many := p.Index != nil || p.Param != nil && p.Param.Value == "@"
					a.split = a.split || many || !quoted && !numericParam(p)
				} else if !quoted {
					a.split = true
				}
			}
		}
	}
	parts(w.Parts, false)
	a.val = b.String()
	return a
}

// isGlob reports whether an unquoted literal is a pathname pattern.
func isGlob(v string) bool {
	return strings.ContainsAny(v, "*?") || strings.Contains(v, "[") && strings.Contains(v, "]") && len(v) > 1
}

// unescape removes backslash escapes from an unquoted literal.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
