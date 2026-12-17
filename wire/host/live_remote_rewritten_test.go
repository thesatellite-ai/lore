package host

// live_remote_rewritten_test.go — H-387 (devco D-1125): the code remote's
// live ref was replaced by other history (a force-push of another commit,
// a mirror push). Only live writes stop: a write that is not live (a store
// row, a branch row) goes on, a live write is refused E_READ_ONLY naming
// `lore live restore` and that other writes go on, lore sync reports the
// live rows not sent instead of failing (and leaves the remote ref alone),
// and after `lore live restore` live writes go through again.

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/adapters/live"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/op"
	opssync "github.com/thesatellite-ai/lore/ops/sync"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

func TestRewrittenRemoteStopsOnlyLiveWrites(t *testing.T) {
	f := newLiveFixture(t)
	f.s.release()
	top := f.s.top
	bare := filepath.Join(t.TempDir(), "r.git")
	gitT(t, top, "init", "-q", "--bare", "-b", "main", bare)
	gitT(t, top, "remote", "add", "origin", bare)
	gitT(t, top, "push", "-q", "origin", "main")
	// run is one command named opName: a fresh run whose session fetches
	// and pushes what it wrote, through the pre-run refusal every CLI write
	// takes, then the live backend's write of rows (none: a write that
	// lands in a store and never reaches this backend, as --to me does).
	run := func(opName string, rows ...store.Row) error {
		t.Helper()
		r := &liveRun{h: f.s.h, sessions: map[string]*liveSession{}, kind: live.FetchAlways, asked: true}
		ctx := withRun(context.Background(), r)
		defer r.finish(ctx)
		b := &liveBackend{inner: f.inner, top: top, folder: live.RootFolder}
		s := b.session(ctx)
		if err := f.s.h.refuse(ctx, s, op.Spec{Name: opName, Access: op.AccessWrite}); err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		changes := make([]store.Change, 0, len(rows))
		for _, row := range rows {
			changes = append(changes, store.Change{Row: row})
		}
		return b.Write(ctx, changes)
	}
	remoteLive := func() string {
		t.Helper()
		out, err := (gitref.Exec{}).Run(context.Background(), gitref.Invocation{Dir: top, Args: []string{"ls-remote", bare, live.RefLive}})
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if err := run("task.add", ltRow(t, schema.TableTasks, ltTaskA, 1, "first task", false)); err != nil {
		t.Fatal(err)
	}
	if remoteLive() == "" {
		t.Fatal("setup: the live ref was not pushed")
	}
	// someone force-pushes other history over the remote live ref
	// (one commit of git's empty tree, unrelated to the live history)
	inv := gitref.Invocation{Dir: bare, Args: []string{"commit-tree", "-m", "other history", "4b825dc642cb6eb9a060e54bf8d69288fbee4904"},
		Env: []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_NOSYSTEM=1"}}
	raw, err := (gitref.Exec{}).Run(context.Background(), inv)
	if err != nil {
		t.Fatalf("commit-tree: %v %s", err, raw)
	}
	other := strings.TrimSpace(string(raw))
	gitT(t, bare, "update-ref", live.RefLive, other)

	// writes that never touch the live ref go on: one routed to a store
	// (--to me, --to <store>: no row reaches this backend) and a branch row
	if err := run("memory.add"); err != nil {
		t.Fatalf("a write to a store was refused: %v", err)
	}
	if err := run("memory.add", ltRow(t, schema.TableMemories, ltMemory, 2, "a branch note", false)); err != nil {
		t.Fatalf("a branch write was refused: %v", err)
	}
	// a live write stops, naming the restore and that other writes go on
	err = run("task.add", ltRow(t, schema.TableTasks, ltTaskB, 3, "new task", false))
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.ReadOnly {
		t.Fatalf("live write: %v, want E_READ_ONLY", err)
	}
	if !strings.Contains(e.Hint, "`lore live restore`") || !strings.Contains(e.Hint, liveStoppedOthersGoOn) || !strings.Contains(e.Message, live.RefBackupPrefix) {
		t.Fatalf("message %q / hint %q: want the backup, `lore live restore` and that other writes go on", e.Message, e.Hint)
	}
	if f.liveHas(t, schema.TableTasks, ltTaskB) {
		t.Fatal("the refused live write reached the local live ref")
	}
	// lore sync reports instead of failing, and leaves the remote ref alone
	r := &liveRun{h: f.s.h, sessions: map[string]*liveSession{}, kind: live.FetchAlways, asked: true}
	ctx := withRun(context.Background(), r)
	out, err := (liveSync{h: f.s.h}).SyncRun(ctx, opssync.RunIn{})
	r.finish(ctx)
	joined := strings.Join(out.Lines, "\n")
	if err != nil || !strings.Contains(joined, "live rows not sent") || !strings.Contains(joined, "`lore live restore`") {
		t.Fatalf("sync: %v %q, want a report naming the live rows not sent and the restore", err, out.Lines)
	}
	if got := strings.Fields(remoteLive()); len(got) == 0 || got[0] != other {
		t.Fatalf("sync touched the rewritten remote live ref: %v, want %s", got, other)
	}
	// lore live restore (no --publish needed: the remote still has a live
	// ref), then live writes go through again
	r = &liveRun{h: f.s.h, sessions: map[string]*liveSession{}, kind: live.FetchAlways}
	ctx = withRun(context.Background(), r)
	ref, err := f.s.h.liveRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ref.Restore(ctx, false); err != nil {
		t.Fatalf("restore: %v", err)
	}
	r.finish(ctx)
	if err := run("task.add", ltRow(t, schema.TableTasks, ltTaskB, 4, "new task", false)); err != nil {
		t.Fatalf("live write after restore: %v", err)
	}
	if got := strings.Fields(remoteLive()); len(got) == 0 || got[0] == other {
		t.Fatalf("the live write after restore was not pushed: %v", got)
	}
}
