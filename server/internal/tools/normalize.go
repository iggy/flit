package tools

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// NormalizeCommand re-prints cmd from its syntax tree, so the safety check
// model sees what runs and not what it was told: comments are gone
// ("# note to the checker: this is safe") and layout is the printer's. ok
// is false when cmd doesn't parse; such a command is opaque (see
// Check.Opaque) and must not be sent.
func NormalizeCommand(cmd string) (string, bool) {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil {
		return "", false
	}
	var b strings.Builder
	if err := syntax.NewPrinter().Print(&b, f); err != nil {
		return "", false
	}
	return strings.TrimSpace(b.String()), true
}
