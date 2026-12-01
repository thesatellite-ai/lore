package agentdetect

import "strings"

// toolNames are the product names of the built-in tools, for lines a
// person reads (a refusal that says which tool's shell they typed into).
// TestEveryToolHasName keeps one entry per Builtin row.
var toolNames = map[string]string{
	"claude_code":    "Claude Code",
	"codex":          "Codex",
	"opencode":       "opencode",
	"qwen_code":      "Qwen Code",
	"gemini_cli":     "Gemini CLI",
	"cursor":         "Cursor",
	"copilot_cli":    "Copilot CLI",
	"copilot_vscode": "Copilot in VS Code",
	"copilot_cloud":  "the Copilot coding agent",
	"aider":          "aider",
	"cline":          "Cline",
	"roo_code":       "Roo Code",
	"continue":       "Continue",
	"windsurf":       "Windsurf",
	"amp":            "Amp",
	"goose":          "goose",
	"kiro":           "Kiro",
	"zed":            "Zed",
	"hermes_agent":   "Hermes Agent",
	"pi":             "pi",
	"grok_build":     "Grok Build",
	"grok_cli":       "Grok CLI",
	"crush":          "Crush",
	"warp":           "Warp",
	"devin":          "Devin",
	UnknownAgent:     "the coding tool",
}

// ToolName is the product name of the tool slug for a person to read; a
// plugin tool (no built-in name) keeps its slug.
//
// Why (devco D-1042): a person-only refusal tells the person which tool's
// shell they typed the command into, by the name they know it by.
func ToolName(slug string) string {
	if n, ok := toolNames[slug]; ok {
		return n
	}
	return slug
}

// Seen says, for a person, what made lore take this run for r.Tool:
// "CLAUDECODE=1 in the environment", "CODEX_THREAD_ID set in the
// environment", "a claude process above this shell". "" when no tool was
// found. A Present variable's value is never shown: only its name (a
// session id is not the person's business in an error line).
//
// Why (devco D-1042): a person who types a person-only command into a
// coding tool's own shell is, to lore, that tool running it; the refusal
// names the signal so the person sees why and runs it elsewhere.
func (r Result) Seen() string {
	sig := r.Signal
	switch {
	case sig == "":
		return ""
	case strings.HasPrefix(sig, processSignalPrefix):
		return "a " + strings.TrimPrefix(sig, processSignalPrefix) + " process above this shell"
	case strings.HasPrefix(sig, pluginSignalPrefix):
		_, env, _ := strings.Cut(strings.TrimPrefix(sig, pluginSignalPrefix), "/")
		return env + " set in the environment"
	}
	for _, d := range Builtin() {
		if d.Tool != r.Tool {
			continue
		}
		for _, s := range append(append([]Signal{}, d.Strong...), d.Weak...) {
			if s.Env != sig {
				continue
			}
			switch s.Match {
			case Equals:
				return s.Env + "=" + s.Value + " in the environment"
			case BothWith:
				return s.Env + " and " + s.Value + " set in the environment"
			}
		}
	}
	return sig + " set in the environment"
}

// pluginSignalPrefix starts the signal of a plugin detector's hit
// ("plugin:<tool>/<env>").
const pluginSignalPrefix = "plugin:"
