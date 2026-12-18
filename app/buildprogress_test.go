package app

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuf is a strings.Builder safe for the progress goroutine.
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestBuildProgressLinesD1141 is devco:D-1141 (bug hunt H-403): with lore
// doctor no longer building the whole read cache, the first lore sql,
// search or ask on a big store builds it (a minute or two at a million
// rows) and printed nothing meanwhile. On a terminal a build still running
// after the delay says what it does, again every interval, and when it
// ends; overlapping builds share one run of lines; a short build prints
// nothing.
func TestBuildProgressLinesD1141(t *testing.T) {
	var out lockedBuf
	p := &buildProgress{out: &out, delay: 20 * time.Millisecond, every: 30 * time.Millisecond}

	p.begin()() // shorter than the delay
	if got := out.String(); got != "" {
		t.Fatalf("a short build printed %q, want nothing", got)
	}

	endA := p.begin()
	endB := p.begin() // overlaps A: one run of lines
	time.Sleep(90 * time.Millisecond)
	endA()
	if got := out.String(); strings.Contains(got, "built in") {
		t.Fatalf("the run ended while a build still ran:\n%s", got)
	}
	endB()
	endB() // a second call of one end changes nothing
	got := out.String()
	if strings.Count(got, "lore: building the read cache from the row files") != 1 {
		t.Errorf("want one opening line:\n%s", got)
	}
	if !strings.Contains(got, "lore: still building the read cache (") {
		t.Errorf("want an interval line:\n%s", got)
	}
	if !strings.HasSuffix(got, "\n") || strings.Count(got, "lore: read cache built in ") != 1 {
		t.Errorf("want one closing line:\n%s", got)
	}

	var nilP *buildProgress // not a terminal: no lines, no goroutine
	nilP.begin()()
	if newBuildProgress(nil) != nil {
		t.Error("no stderr: want no progress")
	}
}

// TestBuildProgressWithoutPaceD1141: a person's GOGC or GOMEMLIMIT leaves
// the collector alone, but a terminal still gets the progress lines.
func TestBuildProgressWithoutPaceD1141(t *testing.T) {
	var out lockedBuf
	p := &buildProgress{out: &out, delay: time.Millisecond, every: time.Hour}
	pace := cacheBuildPace(func(k string) string {
		if k == "GOGC" {
			return "200"
		}
		return ""
	}, p)
	if pace == nil {
		t.Fatal("a terminal with the person's GOGC got no progress")
	}
	end := pace() // what the engine calls when a build from nothing starts
	time.Sleep(20 * time.Millisecond)
	end()
	if got := out.String(); !strings.Contains(got, "lore: read cache built in ") {
		t.Errorf("want the progress lines under the person's GOGC:\n%s", got)
	}
}
