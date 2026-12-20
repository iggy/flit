package tools

import (
	"regexp"
	"strings"
)

// redactMark stands in for a secret in a redacted command.
const redactMark = "[REDACTED]"

// Pieces shared by the regexps below.
const (
	// quotedValue is a non-empty "double" or 'single' quoted string.
	quotedValue = `"(?:[^"\\]|\\.)+"|'[^']+'`
	// bareChar is one unit of an unquoted value: a ${...} reference, a
	// backslash escape, or a character that is not a blank and not shell
	// syntax (a lone } is syntax: it closes ${X=abc}).
	bareChar = `(?:\$\{[^}\s]*\}|\\.|[^\s;|&)<>}'"\\])`
	// bareValue is an unquoted value.
	bareValue = bareChar + `+`
	// bareValueNoDash is bareValue that doesn't start with "-", so that in
	// "--token --verbose" the next flag isn't taken for the token.
	bareValueNoDash = `(?:\$\{[^}\s]*\}|\\.|[^\s;|&)<>}'"\\-])` + bareChar + `*`
	// urlScheme starts a URL, e.g. "https://" or "git+ssh://".
	urlScheme = `[A-Za-z][A-Za-z0-9+.-]*://`
	// authHeader is the name of an HTTP auth header, its colon and the blanks
	// after it.
	authHeader = `(?:proxy-)?authorization[ \t]*:[ \t]*`
	// secretVarName is the name of a variable that holds a secret: it ends in
	// _KEY, _TOKEN or _SECRET, contains PASSWORD or PASSWD, or is one of the
	// bare names TOKEN, SECRET and APIKEY. A bare KEY is too common to count.
	secretVarName = `(?:[A-Za-z0-9_]*_(?:KEY|TOKEN|SECRET)|TOKEN|SECRET|APIKEY|[A-Za-z0-9_]*(?:PASSWORD|PASSWD)[A-Za-z0-9_]*)`
	// secretFlagName is the name of a long flag that takes a secret: it ends
	// in key, token or secret (after a - or _, or as the whole name), or
	// contains password or passwd.
	secretFlagName = `--(?:(?:[A-Za-z0-9_-]*[-_])?(?:key|token|secret|apikey)|[A-Za-z0-9_-]*(?:password|passwd)[A-Za-z0-9_-]*)`
)

// Rule 1a: an auth header inside a quoted string, as in
// -H "Authorization: Bearer abc". Everything up to the closing quote (or the
// end of the line) is the value. Group 1 is the quote and the header name,
// group 2 the value. A header with no value (grep "authorization: ") is left
// alone.
var reAuthQuoted = regexp.MustCompile(`(?i)(["']` + authHeader + `)([^\s"'][^"'\r\n]*)`)

// Rule 1b: an auth header outside quotes, as in a heredoc or an echo. The
// value runs to the end of the line, but stops at shell operators so that
// "echo Authorization: x; rm -rf /" still shows the rm.
var reAuthBare = regexp.MustCompile(`(?i)\b(` + authHeader + `)([^\s"'][^"'\r\n;|&<>]*)`)

// Rule 1c: the password of curl's -u/--user (and --proxy-user/-U), as in
// curl -u alice:pw. The password is hidden, the user name stays. The curl in
// front keeps docker's "-u 1000:1000" and sort's "-u" out of it; quoted
// strings are skipped whole so a ; inside one doesn't end the command.
// Group 1 is everything up to the value; the user part (with its opening
// quote) and the password follow once for each quoting style.
var reCurlUser = regexp.MustCompile(
	`(\bcurl\b(?:[^;|&\r\n"']|"[^"]*"|'[^']*')*?[ \t](?:-[A-Za-z]*[uU]|--user|--proxy-user)(?:=|[ \t]+))` +
		`(?:("[^"\s:]*:)([^"]+)|('[^'\s:]*:)([^']+)|([^\s"':;|&]*:)([^\s"';|&]+))`)

// Rule 2: a bearer token anywhere. A variable reference or a command
// substitution isn't a token, so Bearer $TOKEN stays as it is.
var reBearer = regexp.MustCompile(`(?i)\b(bearer[ \t]+)[A-Za-z0-9._~+/=-]+`)

// Rule 3a: user:pass@ in a URL. The password may hold an @ (people write
// them), so it runs to the last @ before the first / ? or #. Group 1 is the
// scheme and user, group 2 the password, group 3 the @.
var reURLPass = regexp.MustCompile(`(` + urlScheme + `[^\s/@:'"]*:)([^\s/?#'"]+)(@)`)

// Rule 3b: a lone token as the user of a URL, as in https://TOKEN@host. It
// has to look like a token: 20 or more of [A-Za-z0-9_-].
var reURLToken = regexp.MustCompile(`(` + urlScheme + `)[A-Za-z0-9_-]{20,}(@)`)

// Rule 4: NAME=value for a secret variable name, as a command prefix, after
// export, or on its own. Also matches inside a URL query (?token=abc) and
// after -e (docker run -e API_KEY=abc). Group 1 is the character before the
// name, group 2 the name and "=", group 3 the value with its quotes.
var reAssign = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_$])(` + secretVarName + `=)(` + quotedValue + `|` + bareValue + `)`)

// Rule 5: --flag=value or --flag value for a secret flag name. Short flags
// are too ambiguous (-p) and aren't touched. Group 1 is the character before
// the flag, group 2 the flag; then "=" and the value (groups 3 and 4) or
// blanks and the value (groups 5 and 6).
var reFlag = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_-])(` + secretFlagName + `)` +
	`(?:(=)(` + quotedValue + `|` + bareValue + `)|([ \t]+)(` + quotedValue + `|` + bareValueNoDash + `))`)

// reFlagTakesNoSecret matches flag names like --password-stdin and
// --password-file: they say where the secret is, they don't hold it.
var reFlagTakesNoSecret = regexp.MustCompile(`(?i)[-_](?:stdin|file|env|prompt)$`)

// Rule 6: well-known token shapes anywhere: GitHub (ghp_ gho_ ghu_ ghs_
// ghr_ and github_pat_), GitLab (glpat-), OpenAI and Anthropic (sk-, which
// covers sk-ant- and sk-proj-), Slack (xoxa- xoxb- xoxp- xoxr- xoxs-) and AWS
// access key ids (AKIA, ASIA). The \b keeps words like "risk-assessment"
// out of it.
var reTokenShape = regexp.MustCompile(`\b(?:` +
	`gh[pousr]_[A-Za-z0-9]{30,}` +
	`|github_pat_[A-Za-z0-9_]{20,}` +
	`|glpat-[A-Za-z0-9_-]{20,}` +
	`|sk-[A-Za-z0-9_-]{20,}` +
	`|xox[abprs]-[A-Za-z0-9-]{10,}` +
	`|(?:AKIA|ASIA)[0-9A-Z]{16}\b` +
	`)`)

// reVarRef is a plain variable reference: $NAME or ${NAME}.
var reVarRef = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*\})$`)

// RedactSecrets replaces obvious secrets in a shell command with [REDACTED],
// before the command is sent to a third-party safety check model. None of
// them help judge whether the command is safe. Best effort: it catches the
// common shapes, not every secret.
//
// It hides:
//   - the value of Authorization and Proxy-Authorization headers, and the
//     password of curl -u user:pass;
//   - the token after Bearer;
//   - the password in scheme://user:pass@host, and a token-like user in
//     scheme://token@host;
//   - the value of NAME=value for names ending in _KEY, _TOKEN or _SECRET,
//     containing PASSWORD or PASSWD, or named TOKEN, SECRET or APIKEY;
//   - the value of flags like --api-key, --token, --client-secret and
//     --password, as --flag=value or --flag value;
//   - GitHub, GitLab, OpenAI, Anthropic, Slack and AWS key shapes.
//
// Names, flags, quotes and the rest of the command stay, so the command
// still reads the same. Two things are never hidden: a plain variable
// reference such as TOKEN=$GITHUB_TOKEN (it reveals nothing), and a value
// with a command substitution ($( or a backtick) in it, which is code the
// checker has to see.
//
// RedactSecrets is idempotent: redacting a redacted command changes nothing.
func RedactSecrets(cmd string) string {
	if cmd == "" {
		return cmd
	}
	cmd = replaceGroups(reAuthQuoted, cmd, func(g []string) string { return g[1] + mask(g[2]) })
	cmd = replaceGroups(reAuthBare, cmd, func(g []string) string { return g[1] + mask(g[2]) })
	cmd = replaceGroups(reCurlUser, cmd, redactCurlUser)
	cmd = reBearer.ReplaceAllString(cmd, "${1}"+redactMark)
	cmd = replaceGroups(reURLPass, cmd, func(g []string) string { return g[1] + mask(g[2]) + g[3] })
	cmd = reURLToken.ReplaceAllString(cmd, "${1}"+redactMark+"${2}")
	cmd = replaceGroups(reAssign, cmd, func(g []string) string { return g[1] + g[2] + maskQuoted(g[3]) })
	cmd = replaceGroups(reFlag, cmd, redactFlag)
	return reTokenShape.ReplaceAllString(cmd, redactMark)
}

// redactCurlUser hides the password of a curl -u match (see reCurlUser).
func redactCurlUser(g []string) string {
	user := g[2] + g[4] + g[6]
	pass := g[3] + g[5] + g[7]
	return g[1] + user + mask(pass)
}

// redactFlag hides the value of a secret flag match (see reFlag).
func redactFlag(g []string) string {
	if reFlagTakesNoSecret.MatchString(g[2]) {
		return g[0]
	}
	sep, val := g[3], g[4]
	if sep == "" {
		sep, val = g[5], g[6]
	}
	return g[1] + g[2] + sep + maskQuoted(val)
}

// hideable reports whether v should be replaced. It shouldn't when it is
// empty or already redacted, when it is a plain variable reference (it
// reveals nothing), or when it holds a command substitution (the checker has
// to see the code).
func hideable(v string) bool {
	if v == "" || v == redactMark {
		return false
	}
	if strings.Contains(v, "$(") || strings.Contains(v, "`") {
		return false
	}
	return !reVarRef.MatchString(v)
}

// mask returns the mark in place of v, or v itself when it isn't hideable.
func mask(v string) string {
	if !hideable(v) {
		return v
	}
	return redactMark
}

// maskQuoted is mask for a shell word that may be quoted. The quotes stay,
// so "abc" becomes "[REDACTED]".
func maskQuoted(v string) string {
	if n := len(v); n >= 2 && (v[0] == '"' || v[0] == '\'') && v[n-1] == v[0] {
		return v[:1] + mask(v[1:n-1]) + v[n-1:]
	}
	return mask(v)
}

// replaceGroups is ReplaceAllStringFunc with the submatches: fn gets the
// whole match as g[0] and each group after it ("" for a group that didn't
// take part), and returns the replacement for the whole match.
func replaceGroups(re *regexp.Regexp, s string, fn func(g []string) string) string {
	matches := re.FindAllStringSubmatchIndex(s, -1)
	if matches == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		g := make([]string, len(m)/2)
		for i := range g {
			if m[2*i] >= 0 {
				g[i] = s[m[2*i]:m[2*i+1]]
			}
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(fn(g))
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}
