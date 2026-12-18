package app

// buildprogress.go — what a person at a terminal sees while a command
// builds a store's read cache from nothing (bug hunt H-403, devco:D-1141).
// Such a build reads every row file once: a minute or two on a store of
// a million rows (a new machine, a removed ~/.lore/cache, the first lore
// sql, search or ask after lore doctor stopped building it as a side
// effect). The command printed nothing in that time. Now, when stderr is
// a terminal and the build is still running after buildProgressDelay, one
// line says what it is doing, another every buildProgressEvery, and one
// when it ends. A build shorter than the delay, or output that is not a
// terminal (a script, an agent, a pipe), prints nothing.

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/term"
)

// buildProgressDelay is how long a build runs before its first line;
// buildProgressEvery the time between the lines after it.
const (
	buildProgressDelay = 2 * time.Second
	buildProgressEvery = 15 * time.Second
)

// buildProgress prints the progress lines of the cache builds of one
// command; overlapping builds (RefreshAll reads the next store while it
// applies one) share one run of lines.
type buildProgress struct {
	out          io.Writer
	delay, every time.Duration
	mu           sync.Mutex
	running      int
	stop         chan struct{}
	done         chan struct{}
}

// newBuildProgress is the progress of a command whose stderr is out, nil
// (no lines) when out is not a terminal.
func newBuildProgress(out *os.File) *buildProgress {
	if out == nil || !term.IsTerminal(int(out.Fd())) {
		return nil
	}
	return &buildProgress{out: out, delay: buildProgressDelay, every: buildProgressEvery}
}

// begin notes a build from nothing starting and returns its end. The
// first build that starts while none runs starts the lines; the last that
// ends stops them.
func (p *buildProgress) begin() (end func()) {
	if p == nil {
		return func() {}
	}
	p.mu.Lock()
	p.running++
	if p.running == 1 {
		p.stop, p.done = make(chan struct{}), make(chan struct{})
		go p.lines(p.stop, p.done)
	}
	p.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			p.running--
			var stop, done chan struct{}
			if p.running == 0 {
				stop, done = p.stop, p.done
			}
			p.mu.Unlock()
			if stop != nil {
				close(stop)
				<-done // the last line is out before the command prints its own
			}
		})
	}
}

// lines prints the progress of one run of builds until stop closes.
func (p *buildProgress) lines(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	start := time.Now()
	wait := time.NewTimer(p.delay)
	defer wait.Stop()
	select {
	case <-stop:
		return // a short build: no line
	case <-wait.C:
	}
	_, _ = fmt.Fprintln(p.out, "lore: building the read cache from the row files (once, after the cache was emptied or on a new machine; a store of a million rows takes a minute or two)...")
	tick := time.NewTicker(p.every)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			_, _ = fmt.Fprintf(p.out, "lore: read cache built in %s\n", time.Since(start).Round(time.Second))
			return
		case <-tick.C:
			_, _ = fmt.Fprintf(p.out, "lore: still building the read cache (%s)...\n", time.Since(start).Round(time.Second))
		}
	}
}
