package agentdetect

import "testing"

// TestEveryToolHasName: each built-in tool has a product name for the
// person-only refusal (devco D-1042), so no refusal prints a bare slug.
func TestEveryToolHasName(t *testing.T) {
	for _, d := range Builtin() {
		if _, ok := toolNames[d.Tool]; !ok {
			t.Errorf("tool %q has no name in toolNames", d.Tool)
		}
	}
	if got := ToolName("acme_helper"); got != "acme_helper" {
		t.Errorf("a plugin tool keeps its slug, got %q", got)
	}
}

// TestSeenNamesTheSignal: Seen says what made lore take the run for a
// tool, per kind of signal (devco D-1042): an Equals marker with its
// value, a Present marker by name only (never its value), the process
// walk, a plugin marker, a pair, the AI_AGENT convention.
func TestSeenNamesTheSignal(t *testing.T) {
	for _, c := range []struct {
		name string
		env  map[string]string
		tty  bool
		want string
	}{
		{"weak marker", map[string]string{"CLAUDECODE": "1"}, false, "CLAUDECODE=1 in the environment"},
		{"strong marker", map[string]string{"CLAUDE_CODE_CHILD_SESSION": "1", "CLAUDECODE": "1"}, false, "CLAUDE_CODE_CHILD_SESSION=1 in the environment"},
		{"present marker", map[string]string{"CODEX_THREAD_ID": "thread-secret-value"}, true, "CODEX_THREAD_ID set in the environment"},
		{"pair", map[string]string{"AGENT_CONTEXT_OUT": "/x", "AGENT_DISPLAY_OUT": "/y"}, true, "AGENT_CONTEXT_OUT and AGENT_DISPLAY_OUT set in the environment"},
		{"convention", map[string]string{"AI_AGENT": "acme-bot"}, true, "AI_AGENT set in the environment"},
	} {
		t.Run(c.name, func(t *testing.T) {
			res, err := Detect(Inputs{Getenv: func(n string) string { return c.env[n] }, TTY: c.tty})
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Seen(); got != c.want {
				t.Fatalf("Seen() = %q, want %q (result %+v)", got, c.want, res)
			}
		})
	}
	for _, c := range []struct {
		res  Result
		want string
	}{
		{Result{Tool: "claude_code", Signal: processSignalPrefix + "claude"}, "a claude process above this shell"},
		{Result{Tool: "acme_helper", Signal: pluginSignalPrefix + "acme_helper/ACME_HELPER_RUN"}, "ACME_HELPER_RUN set in the environment"},
		{Result{}, ""},
	} {
		if got := c.res.Seen(); got != c.want {
			t.Errorf("Seen(%+v) = %q, want %q", c.res, got, c.want)
		}
	}
}
