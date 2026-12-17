package app

// linkremap.go — the post-rewrite hook's commit-link remap (H-8): git
// hands the hook the old → new sha of every commit a rebase or an amend
// rewrote, and link.remap moves each commit link to its new sha. It runs
// through the runner, as a command would (live rows, leak checks), only
// when a commit link may name a rewritten commit (wire/linkgate.go): a
// rewrite no link names opens no store (devco:D-1115).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/thesatellite-ai/lore/op"
	opslink "github.com/thesatellite-ai/lore/ops/link"
	hosthooks "github.com/thesatellite-ai/lore/wire/host"
)

// linkRemapHook runs link.remap for the rewritten pairs and returns the
// entity ids whose links moved (the hook prints the line and, after a
// rebase, commits them: rewrite_rows.go); it never fails the hook: a
// refusal is one stderr line naming the command to run by hand.
func linkRemapHook(r *hosthooks.Runner) hosthooks.RewriteRemap {
	return func(ctx context.Context, pairs []string) []string {
		olds := make([]string, 0, len(pairs))
		for _, p := range pairs {
			old, _, _ := strings.Cut(p, "=")
			olds = append(olds, old)
		}
		if !r.App().CommitLinksMayName(ctx, olds) {
			return nil // no link names a rewritten commit: nothing to open the stores for (devco:D-1115)
		}
		e, ok := r.App().Registry().Lookup(opslink.OpRemap)
		if !ok {
			return nil
		}
		body, err := json.Marshal(opslink.RemapIn{Pairs: pairs})
		if err != nil {
			return nil
		}
		res, err := r.Run(ctx, e, op.JSONDecoder{Body: body}, op.Caller{Yes: true})
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "lore: commit links still name the commits before the rewrite: "+err.Error()+" (run: lore link remap --pair <old>=<new>)") // a hook: stderr is all there is
			return nil
		}
		out, ok := res.Value().Interface().(opslink.RemapOut)
		if !ok || out.Count == 0 {
			return nil
		}
		ids := make([]string, 0, len(out.Data))
		for _, m := range out.Data {
			ids = append(ids, m.EntityID)
		}
		return ids
	}
}
