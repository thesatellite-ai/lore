package batch_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/internal/opstest"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/ops/batch"
	"github.com/thesatellite-ai/lore/store"
)

// adminOnlyGuard refuses every row whose body holds "admin only", as the
// role rule refuses a member's edit of a company must rule.
type adminOnlyGuard struct{}

func (adminOnlyGuard) GuardWrite(_ context.Context, _ store.Source, writes []engine.GuardedWrite) error {
	cause := &engine.GuardRefused{Ask: "an admin of acme (Ada)"}
	for _, w := range writes {
		if v, ok := w.After.Fields["body"]; ok && v != nil && strings.Contains(v.String(), "admin only") {
			cause.Rows = append(cause.Rows, engine.RefusedRow{ID: w.After.ID.String(), Why: w.After.ID.String() + " is admin only"})
		}
	}
	if len(cause.Rows) == 0 {
		return nil
	}
	e := errs.New(errs.Refused, "only an admin may")
	e.Cause = cause
	return e
}

// TestBatchApplyListsRefusedLines (devco:D-1038, owner urgent 2026-12-01):
// a file holding lines the role rule refuses the caller is refused whole,
// by the dry run exactly as by the apply, naming every such line and its
// rows (never a line the caller may write), with nothing written; before,
// the dry run passed and the apply's refusal named one row of the whole
// stage. --skip-refused applies the other lines and writes the refused
// ones, as they were, to <file>.refused.jsonl for an admin.
func TestBatchApplyListsRefusedLines(t *testing.T) {
	h := opstest.New(t)
	eng, err := h.App.Engine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	eng.SetWriteGuard(adminOnlyGuard{})
	mine := h.ID(h.MustYes(memAdd, `{"body":"mine before"}`))
	lines := []string{
		`{"op": "memory add", "input": {"body": "mine one"}}`,
		`{"op": "memory add", "input": {"body": "admin only one"}}`,
		"# a comment line keeps its number",
		`{"op": "memory edit", "input": {"id": "` + mine + `", "body": "mine after"}}`,
		`{"op": "memory add", "input": {"body": "admin only two"}}`,
	}
	file := filepath.Join(t.TempDir(), "notes.jsonl")
	if err = os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refusedFile := filepath.Join(filepath.Dir(file), "notes.refused.jsonl")
	for _, in := range []string{`{"file":"` + file + `","dry_run":true}`, `{"file":"` + file + `"}`} {
		msg := h.Fails(batch.OpApply, in, errs.Refused)
		for _, want := range []string{"2 line(s) change what only an admin of the org may change, so nothing was written", "line 2 (", "line 5 (", "is admin only"} {
			if !strings.Contains(msg, want) {
				t.Errorf("devco:D-1038: %s: refusal misses %q:\n%s", in, want, msg)
			}
		}
		if !strings.Contains(hintOf(h, in), "then ask an admin of acme (Ada) to run: lore batch apply --file ") {
			t.Errorf("devco:D-1038: %s: the hint names no admin line", in)
		}
		if strings.Contains(msg, "line 1 ") || strings.Contains(msg, "line 4 ") {
			t.Errorf("devco:D-1038: %s: the refusal names a line the caller may write:\n%s", in, msg)
		}
	}
	list := opstest.Text(h.Must(memList, `{}`))
	if strings.Contains(list, "mine one") || strings.Contains(list, "mine after") {
		t.Fatalf("devco:D-1038: a refused file wrote lines: %q", list)
	}
	if _, err = os.Stat(refusedFile); err == nil {
		t.Fatalf("a refused apply wrote %s", refusedFile)
	}

	dry := opstest.Text(h.Must(batch.OpApply, `{"file":"`+file+`","skip_refused":true,"dry_run":true}`))
	if !strings.Contains(dry, "checked 4 line(s): 2 line(s) would be written") || !strings.Contains(dry, "skipped 2 line(s)") {
		t.Errorf("--skip-refused --dry-run: %q", dry)
	}
	out := opstest.Text(h.MustYes(batch.OpApply, `{"file":"`+file+`","skip_refused":true}`))
	if !strings.Contains(out, "applied 2 line(s)") || !strings.Contains(out, "ask an admin of acme (Ada) to run: lore batch apply --file "+refusedFile) {
		t.Errorf("--skip-refused: %q", out)
	}
	list = opstest.Text(h.Must(memList, `{}`))
	if !strings.Contains(list, "mine one") || !strings.Contains(list, "mine after") || strings.Contains(list, "admin only") {
		t.Errorf("--skip-refused wrote %q, want the caller's two lines only", list)
	}
	raw, err := os.ReadFile(refusedFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(raw)); got != lines[1]+"\n"+lines[4] {
		t.Errorf("refused file holds %q, want lines 2 and 5 as they were", got)
	}
}

// hintOf runs batch.apply with in, which must be refused, and returns the
// error's hint.
func hintOf(h *opstest.H, in string) string {
	_, err := h.Run(batch.OpApply, in)
	var e *errs.Error
	if errors.As(err, &e) {
		return e.Hint
	}
	return ""
}
