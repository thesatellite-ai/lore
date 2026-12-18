package orgcfg

// gitstream.go — a git read handed over one NUL-ended record at a time
// (bug hunt H-385, devco:D-1123): a listing of every path of a store of a
// million rows is ~90 MB, and gitRun holds the whole of it (gitfast's
// in-process answer builds it in one growing buffer).

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/thesatellite-ai/lore/logic/gitenv"
)

// gitStreamZ runs git with args (always the git program, never gitfast)
// and calls each with every non-empty NUL-ended record of its stdout as
// git writes it. The process is killed when ctx ends.
func gitStreamZ(ctx context.Context, each func(string), args ...string) error {
	bin, err := exec.LookPath(gitBin)
	if err != nil {
		return fmt.Errorf("orgcfg: git is not installed: %w", err)
	}
	if why, refused := gitenv.StoreNetRefused(os.Environ(), args); refused {
		return fmt.Errorf("orgcfg: %s", why)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := &exec.Cmd{Path: bin, Args: append([]string{bin}, args...)}
	cmd.Env = gitenv.Clean(os.Environ()) // never a hook's GIT_DIR (issue #6)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("orgcfg: start git: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("orgcfg: start git: %w", err)
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill() // a failed kill means it already exited; Wait reports it
		case <-done:
		}
	}()
	r := bufio.NewReaderSize(out, 64<<10)
	for {
		rec, rerr := r.ReadString(0)
		if p := strings.TrimSuffix(rec, "\x00"); p != "" {
			each(p)
		}
		if rerr != nil {
			break
		}
	}
	werr := cmd.Wait()
	close(done)
	if err := ctx.Err(); err != nil {
		return err
	}
	if werr != nil {
		return fmt.Errorf("orgcfg: git %s: %w: %s", strings.Join(args, " "), werr, strings.TrimSpace(stderr.String()))
	}
	return nil
}
