package wire

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	opscheck "github.com/thesatellite-ai/lore/ops/check"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	opsorgcmd "github.com/thesatellite-ai/lore/ops/orgcmd"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// TestRefusedCommitCheckOpensNoStore is devco:D-1107 (hunt H-371, a
// leftover of H-370): a commit check whose stores did not change opened no
// store when it passed, but one that refused a secret still opened every
// attached store, for the refusal's audit record and for its hint (whether
// `lore secrets allow` saves here): about a second per refused commit on a
// team store with a long history. A refused check (a secret in the message,
// a staged file carrying one, a message quoting an internal note) now opens
// none, and its refusal text and its audit record are what they were.
func TestRefusedCommitCheckOpensNoStore(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	w := newOrgWorld(t)
	ctx := context.Background()
	mira := w.home(t, "mira")
	h := orgHostAt(t, w.repo, mira)
	if _, err := h.Create(ctx, opsorgcmd.CreateIn{Org: "agency", Store: "agency", OrgFolder: "org", Own: []string{"github.com/agency/*"},
		Key: "human:mira@agency.example", Name: "Mira", Handle: "mira"}, true); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := h.Link(ctx, opsorgcmd.LinkIn{Org: "agency", Project: "acme"}, true); err != nil {
		t.Fatalf("link: %v", err)
	}
	app, err := New(StandaloneOptions(w.repo, mira, w.repo, "test"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, app, opsmemory.OpAdd, `{"body":"the harbor warehouse vendor is paid one week late on purpose every quarter","to":"agency/org"}`, true); err != nil {
		t.Fatalf("memory add --to agency/org: %v", err)
	}
	_ = app.Close()
	t.Chdir(w.repo)
	msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	key := "AKIA" + strings.Repeat("Q", 16)
	// check runs the commit check as a hook process does (a new App from
	// the process's options) and returns how often that App opened the
	// stores
	check := func(in opscheck.LeaksIn) (int64, error) {
		t.Helper()
		l, ok := StandaloneOptions(w.repo, mira, w.repo, "test").Local.Leaks.(*standaloneLeaks)
		if !ok {
			t.Fatal("no standalone leak checker")
		}
		_, err := l.CheckLeaks(ctx, in)
		a, aerr := l.appOf()
		if aerr != nil {
			t.Fatal(aerr)
		}
		defer func() { _ = a.Close() }()
		return a.stateOpens.Load(), err
	}
	message := func(text string) (int64, error) {
		t.Helper()
		if err := os.WriteFile(msg, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return check(opscheck.LeaksIn{CommitMsg: msg})
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", w.repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	refused := func(what string, opens int64, err error, mustSay string) {
		t.Helper()
		if !errs.Has(err, errs.LeakBlocked) {
			t.Fatalf("%s: passed (%v), want E_LEAK_BLOCKED", what, err)
		}
		if full := err.Error(); !strings.Contains(full, mustSay) {
			t.Errorf("%s: the refusal no longer says %q:\n%s", what, mustSay, full)
		}
		if opens != 0 {
			t.Errorf("%s: the refused commit check opened the stores %d time(s), want none: a refusal reads what a passing check reads", what, opens)
		}
	}

	if _, err := message("Fix the checkout page"); err != nil { // builds what is kept
		t.Fatalf("first check: %v", err)
	}
	opens, err := message("deploy with " + key)
	refused("a secret in the message", opens, err, "edit the commit message and remove the value")
	if err := os.WriteFile(filepath.Join(w.repo, "deploy.txt"), []byte("key "+key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "deploy.txt")
	opens, err = check(opscheck.LeaksIn{})
	// the hint still names the allow command, not the .gitleaksignore line
	// of a repo lore is not set up in (secretsAllowSaves, devco D-870)
	refused("a staged file with a secret", opens, err, "not a secret? lore secrets allow")
	git("rm", "-q", "--cached", "deploy.txt")
	opens, err = message("FYI the harbor warehouse vendor is paid one week late on purpose every quarter")
	refused("a message quoting an internal note", opens, err, "matches internal note")
}

// TestHookAuditRecordAsOpenRecordsIt (devco:D-1107): the refused hook's
// audit record made without opening the stores is the event the opened
// engine records (same action, store, actor, link and detail), and it asks
// the sink for no session when none can apply.
func TestHookAuditRecordAsOpenRecordsIt(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	w := newOrgWorld(t)
	ctx := context.Background()
	mira := w.home(t, "mira")
	h := orgHostAt(t, w.repo, mira)
	if _, err := h.Create(ctx, opsorgcmd.CreateIn{Org: "agency", Store: "agency", OrgFolder: "org", Own: []string{"github.com/agency/*"},
		Key: "human:mira@agency.example", Name: "Mira", Handle: "mira"}, true); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := h.Link(ctx, opsorgcmd.LinkIn{Org: "agency", Project: "acme"}, true); err != nil {
		t.Fatalf("link: %v", err)
	}
	t.Chdir(w.repo)
	record := func(light bool) (engine.Event, int, int64) {
		t.Helper()
		sink := &captureAudit{}
		opts := StandaloneOptions(w.repo, mira, w.repo, "test")
		opts.Audit = sink
		a, err := New(opts)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = a.Close() }()
		rec := a.AuditSecret
		if light {
			rec = a.hookAuditRecorder(ctx)
		}
		if err := rec(ctx, engine.ActionLeakHookRefused, engine.SecretAudit{Command: hookPreCommit, Result: "hook=pre-commit path=a.txt rule=aws_access_key"}); err != nil {
			t.Fatalf("record (light %v): %v", light, err)
		}
		if len(sink.events) != 1 {
			t.Fatalf("record (light %v): %d events, want 1", light, len(sink.events))
		}
		return sink.events[0], sink.sessionAsks, a.stateOpens.Load()
	}
	opened, _, _ := record(false)
	light, asks, opens := record(true)
	if !reflect.DeepEqual(light, opened) {
		t.Fatalf("the record made without opening the stores differs from the opened engine's:\n%+v\nwant\n%+v", light, opened)
	}
	if opened.Actor.IsZero() {
		t.Fatal("the opened engine's record names no actor")
	}
	if opens != 0 || asks != 0 {
		t.Fatalf("the light record opened the stores %d time(s) and asked the sink for a session %d time(s), want none", opens, asks)
	}
}

// captureAudit is a repo audit sink that keeps every event and answers an
// empty session, as the CLI's chain sink does for a person.
type captureAudit struct {
	mu          sync.Mutex
	events      []engine.Event
	sessionAsks int
}

func (c *captureAudit) Record(_ context.Context, ev engine.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
	return nil
}

func (c *captureAudit) Session(context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessionAsks++
	return "", nil
}
