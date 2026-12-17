package git

// catbatch.go — one `git cat-file --batch` per clone, kept while a
// command reads (devco:D-1128, bug hunt H-390).
//
// Why: each folder of a store clone is its own Backend, and a command that
// reads every folder (lore render's private files, lore sync's render
// after it) read each folder's row files with a `git cat-file --batch` of
// its own: ~20 git processes of one command on a store of 21 folders where
// git itself reads the clone (LORE_GIT_FAST=0, a clone gitfast cannot
// read), each paying git's start and pack open again.
//
// Now such a read goes to the clone's kept cat-file process: started by
// the first read, fed the names of each later read of any folder of the
// clone, and closed after keptBatchIdle without a read (or when lore
// exits: git ends at the end of its input). Only names of fixed content go
// to it (a full object id, "<full commit id>:<path>": what a folder's row
// read names), so what a read returns is the same: those name the same
// objects whenever they are asked. A read that is not plain (a name of an
// index stage or a ref, which a running cat-file may answer as it was, an
// extra environment, a partial clone that must not fetch, an ssh route,
// Windows, where a running git holds its folder open) runs its own process
// as before, and so does any read the kept process fails. A clone replaced
// at its path (a store moved to a new url) gets a new process; an object
// fetched since the process started is found by cat-file's own rescan of
// the packs.

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thesatellite-ai/lore/logic/gitenv"
)

// keptBatchOff turns the kept process off (each read runs its own, as
// before): a test compares the two.
var keptBatchOff = runtime.GOOS == "windows"

// keptBatchIdle is how long a kept cat-file process waits for the next
// read before it is closed. A var: a test sets a short one.
var keptBatchIdle = 5 * time.Second

// errBatchGone is a kept cat-file process that stopped answering; the
// read runs its own process instead.
var errBatchGone = errors.New("git: the kept cat-file process stopped")

// keptBatch is one running `git cat-file --batch` of a clone.
type keptBatch struct {
	// objects is the clone's object folder the process was started on
	objects os.FileInfo
	mu      sync.Mutex
	cmd     *exec.Cmd
	in      io.WriteCloser
	out     *bufio.Reader
	idle    *time.Timer
	dead    bool
}

// catBatchKept reads names through the clone's kept cat-file process into
// out, as catBatch reads them; ok is false when the read cannot use one
// (see the file comment) or the process failed, and the caller runs its
// own.
func (b *Backend) catBatchKept(ctx context.Context, names, env []string, bulk bool, out map[string][]byte) (missing []string, ok bool) {
	if keptBatchOff || len(env) > 0 || len(names) == 0 || !fixedNames(names) || partialCloneAt(b.work) {
		return nil, false
	}
	c := call{dir: b.work, args: []string{"cat-file", "--batch"}}
	if !bulk && !b.byProcess(ctx) {
		return nil, false // gitfast answers it in process: no git at all
	}
	if b.git.routed(c) || ctx.Err() != nil {
		return nil, false
	}
	if _, refused := gitenv.StoreNetRefused(os.Environ(), c.args); refused {
		return nil, false
	}
	args := b.git.argsOf(c)
	kb, err := b.keptBatchFor(args)
	if err != nil {
		return nil, false
	}
	// an object fetched since the process started is found too: cat-file
	// looks for new packs when an object is missing; a clone replaced at
	// this path got a process of its own (keptBatchFor)
	missing, err = kb.read(ctx, names, out)
	if err != nil {
		return nil, false
	}
	return missing, true
}

// fixedNames reports whether every name names fixed content: a full
// object id, or "<full commit id>:<path>". A kept process reads the index
// once and may hold refs as they were when it started, so a name of an
// index stage (":2:<path>") or of a ref ("HEAD:<path>") is read by a
// process of its own, which sees them as they are now.
func fixedNames(names []string) bool {
	for _, n := range names {
		rev, p, cut := strings.Cut(n, ":")
		if !isOID(rev) || (cut && p == "") {
			return false
		}
	}
	return true
}

// keptBatchFor is the clone's kept cat-file process for args, started
// when there is none running.
func (b *Backend) keptBatchFor(args []string) (*keptBatch, error) {
	key := b.git.bin + "\x00" + strings.Join(args, "\x00")
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	objects, serr := os.Stat(filepath.Join(b.work, gitDirName, "objects"))
	if serr != nil {
		return nil, serr
	}
	if kb := cr.batches[key]; kb != nil && !kb.gone() {
		if os.SameFile(kb.objects, objects) {
			return kb, nil
		}
		kb.close() // the clone was replaced at this path: its process reads the old one
	}
	cmd := &exec.Cmd{Path: b.git.bin, Args: append([]string{b.git.bin}, args...), Dir: b.work}
	cmd.Env = append(gitenv.Clean(os.Environ()), envLocale, envNoPrompt)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	kb := &keptBatch{cmd: cmd, in: in, out: bufio.NewReaderSize(stdout, 1<<16), objects: objects}
	kb.idle = time.AfterFunc(keptBatchIdle, kb.close)
	if cr.batches == nil {
		cr.batches = map[string]*keptBatch{}
	}
	cr.batches[key] = kb
	return kb, nil
}

// gone reports whether the process was closed or failed.
func (kb *keptBatch) gone() bool {
	kb.mu.Lock()
	defer kb.mu.Unlock()
	return kb.dead
}

// close ends the process: its input closes, git exits.
func (kb *keptBatch) close() {
	kb.mu.Lock()
	defer kb.mu.Unlock()
	kb.stop()
}

// stop ends the process (kb.mu held).
func (kb *keptBatch) stop() {
	if kb.dead {
		return
	}
	kb.dead = true
	kb.idle.Stop()
	_ = kb.in.Close() // git ends at the end of its input
	if kb.cmd.Process != nil {
		_ = kb.cmd.Process.Kill() // a git still writing an answer nobody reads
	}
	go func() { _ = kb.cmd.Wait() }() // reaped in the background: its exit is not a result
}

// read asks the process for names (catBatch's protocol: one name a line;
// "<name> missing", or "<oid> <type> <size>", the object and a newline).
func (kb *keptBatch) read(ctx context.Context, names []string, out map[string][]byte) ([]string, error) {
	kb.mu.Lock()
	defer kb.mu.Unlock()
	if kb.dead {
		return nil, errBatchGone
	}
	kb.idle.Stop()
	stopWatch := context.AfterFunc(ctx, func() { _ = kb.cmd.Process.Kill() }) // a cancelled read ends the process
	defer stopWatch()
	var in strings.Builder
	for _, n := range names {
		in.WriteString(n + "\n")
	}
	wrote := make(chan error, 1)
	go func() { // written while the answers are read: neither pipe fills up and stalls git
		_, err := io.WriteString(kb.in, in.String())
		wrote <- err
	}()
	got := make(map[string][]byte, len(names))
	var missing []string
	fail := func() ([]string, error) {
		kb.stop()
		<-wrote
		return nil, errBatchGone
	}
	for _, name := range names {
		line, err := kb.out.ReadString('\n')
		if err != nil {
			return fail()
		}
		header := strings.Fields(strings.TrimSuffix(line, "\n"))
		if len(header) >= 2 && header[len(header)-1] == catFileMissing {
			missing = append(missing, name)
			continue
		}
		if len(header) != catFileHeaderFields {
			return fail()
		}
		size, perr := strconv.Atoi(header[2])
		if perr != nil || size < 0 {
			return fail()
		}
		body := make([]byte, size+1)
		if _, err := io.ReadFull(kb.out, body); err != nil || body[size] != '\n' {
			return fail()
		}
		got[name] = body[:size]
	}
	if err := <-wrote; err != nil || ctx.Err() != nil {
		kb.stop()
		return nil, errBatchGone
	}
	kb.idle.Reset(keptBatchIdle)
	for n, doc := range got {
		out[n] = doc
	}
	return missing, nil
}
