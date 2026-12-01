package cli

import (
	"context"
	"errors"
	"strings"

	"github.com/thesatellite-ai/lore/model/errs"
)

// ToolSeen is the coding tool lore took the caller for and what it saw:
// Tool is its product name ("Claude Code"), Seen the signal in words
// ("CLAUDECODE=1 in the environment"). The zero value: no tool detected.
type ToolSeen struct {
	Tool string
	Seen string
}

// WithToolSeen injects how a run learns which coding tool lore detected
// (the binary passes the app's detection). Only a person-only refusal
// reads it (OutsideTool).
func WithToolSeen(f func(context.Context) ToolSeen) Option {
	return func(c *config) { c.toolSeen = f }
}

// OutsideTool is err with a plain hint when it is a person-only refusal
// (an *errs.Error with NeedsPerson set by its maker, not by the class) and
// seen names a detected coding tool: the command must be run by a person
// in a terminal outside that tool, what lore saw, and the exact command to
// run there (args, the process arguments without the program name). The
// other way out the old hint offered after errs.HintOr (an admin's policy
// change, an agent registration) stays after it. Any other error is
// returned as is.
//
// Why (devco D-1042, issue #226 item 3): a person who types a person-only
// command into a coding tool's own shell is detected as that tool, which
// is right (lore cannot tell them apart), but the refusal said "ask a
// person to run it in their own terminal" to the person who just did.
func OutsideTool(err error, seen ToolSeen, args []string) error {
	var e *errs.Error
	if seen.Tool == "" || !errors.As(err, &e) || !e.NeedsPerson {
		return err
	}
	hint := "this command must be run by a person in a terminal outside " + seen.Tool
	if seen.Seen != "" {
		hint += " (lore saw " + seen.Seen + ", so a command typed into " + seen.Tool + "'s own shell counts as " + seen.Tool + ")"
	}
	hint += "; open a separate terminal in the same folder and run: `" + CommandLine(args) + "`"
	if _, other, ok := strings.Cut(e.Hint, errs.HintOr); ok && other != "" {
		hint += errs.HintOr + other
	}
	return e.WithHint(hint)
}

// CommandLine is the `lore …` line that runs args again, each word quoted
// for a POSIX shell when it needs it, so it pastes as it is.
func CommandLine(args []string) string {
	words := make([]string, 0, len(args)+1)
	words = append(words, "lore")
	for _, a := range args {
		words = append(words, shellWord(a))
	}
	return strings.Join(words, " ")
}

// shellWord is a single-quoted a unless it holds only characters a POSIX
// shell passes through unchanged.
func shellWord(a string) string {
	if a != "" && strings.Trim(a, safeShellChars) == "" {
		return a
	}
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}

// safeShellChars never need quoting in a POSIX shell word.
const safeShellChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-"
