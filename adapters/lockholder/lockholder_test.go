package lockholder

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestCommandKeepsWordsNotValues: a holder line names the command by its
// plain words only; flag values (row text, ids) never reach the lock file.
func TestCommandKeepsWordsNotValues(t *testing.T) {
	cases := map[string][]string{
		"lore rule approve":          {"/usr/local/bin/lore", "rule", "approve", "--id", "rul_0123"},
		"lore memory add":            {"lore", "memory", "add", "--body", "secret plan"},
		"lore sync hook post-commit": {"lore", "sync", "hook", "post-commit", "extra"},
		"lore":                       {"lore", "--json"},
		"lore-dev ask":               {"/opt/lore-dev.exe", "ask", "Why so"},
	}
	for want, args := range cases {
		if got := commandOf(args); got != want {
			t.Errorf("commandOf(%q) = %q, want %q", args, got, want)
		}
	}
}

// TestParseLine: the line round-trips; an older "<pid> <time>" line and
// junk parse without a command or at all.
func TestParseLine(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	h := Parse([]byte(Line(now)))
	if h.PID != os.Getpid() || !h.Since.Equal(now) || h.Command == "" {
		t.Fatalf("Parse(Line) = %+v", h)
	}
	if h := Parse([]byte("4242 2026-01-02T03:04:05Z\n")); h.PID != 4242 || h.Command != "" {
		t.Errorf("older line: %+v", h)
	}
	for _, junk := range []string{"", "garbage\n", "-3 x\n"} {
		if h := Parse([]byte(junk)); h.Known() {
			t.Errorf("Parse(%q) = %+v, want unknown", junk, h)
		}
	}
}

// TestWaitSaysOnceAfterASecond: Tick is quiet before NoticeAfter, says the
// holder once after it (with the queue ahead), and Got says the wait.
func TestWaitSaysOnceAfterASecond(t *testing.T) {
	path := t.TempDir() + "/x.lock"
	if err := os.WriteFile(path, []byte("4242 2026-01-02T03:04:05Z lore task add\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var lines []string
	ctx := WithNotice(context.Background(), func(s string) { lines = append(lines, s) })
	start := time.Now()
	w := Begin(ctx, "the live lock", path, start)
	w.Ahead = func() int { return 2 }
	w.Tick(start.Add(500 * time.Millisecond))
	if len(lines) != 0 {
		t.Fatalf("said before a second: %q", lines)
	}
	w.Tick(start.Add(1200 * time.Millisecond))
	w.Tick(start.Add(3 * time.Second))
	w.Got(start.Add(4200 * time.Millisecond))
	want := []string{
		fmt.Sprintf("waiting for the live lock (%s) held by `lore task add`, pid 4242, since ", path),
		"got the live lock after 4.2s",
	}
	if len(lines) != 2 || !strings.HasPrefix(lines[0], want[0]) || !strings.HasSuffix(lines[0], "; 2 more commands wait before this one") || lines[1] != want[1] {
		t.Fatalf("said %q, want %q", lines, want)
	}
	quiet := Begin(ctx, "the live lock", path, start)
	quiet.Got(start.Add(500 * time.Millisecond))
	if len(lines) != 2 {
		t.Errorf("a wait that never said it waited said how long: %q", lines[2:])
	}
}
