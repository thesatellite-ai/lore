// render_stamp.go — where each rendered file came from, and whether it
// still matches (SOURCE_OF_TRUTH rows 10 to 12, DECISIONS_LOG 31).
//
// Every file `lore render` writes is a copy of rows. Each carries a stamp,
// a hash of its inputs: the origin (store, id, HLC) of every row it holds,
// the settings that shape its text, and the text itself before the stamp
// is added. The stamp sits where the file already had a generated header:
//
//	.lore/LORE.md                     the canary  <!-- lore render stamp rnd_<16 hex> (schema v2): … -->
//	~/.lore/render/<repo>/<store>.md  line 2      <!-- lore:inputs <16 hex> -->
//
// LORE.full.md, index.md and the import lines in CLAUDE.local.md carry no
// stamp of their own (their text is fixed by golden tests and transcripts):
// they are compared byte for byte with what render would write now.
//
//	plan (planCommitted / planPrivate, nothing written)
//	  ─▶ file missing          ─▶ CopyMissing
//	  ─▶ stamp differs         ─▶ CopyStale   (a row or setting changed)
//	  ─▶ stamp same, bytes not ─▶ CopyEdited  (edited by hand)
//
// Same inputs, same stamp: the hash reads only row files (identical in
// every clone) and committed settings, never a time or a machine path, so
// two clones render the same bytes (SC-12, the team golden test).

package renderhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/logic/toolprofile"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/fspath"
	"github.com/thesatellite-ai/lore/model/ids"
	opsrender "github.com/thesatellite-ai/lore/ops/render"
	"github.com/thesatellite-ai/lore/wire"
)

// stampHexLen is the stamp's length in hex digits (64 bits, as the canary
// always was).
const stampHexLen = 16

// renderFixCommand is the fix of every rendered copy.
const renderFixCommand = "lore render"

// canaryRe finds LORE.md's canary (its stamp) in the first line: the
// line canaryLine writes, or the "AICODER:CANARY=" spelling renders before
// 2026-11-13 wrote, so a file rendered then still reads as current.
var canaryRe = regexp.MustCompile(`(?:AICODER:CANARY=|lore render stamp )(` + string(ids.PrefixRenderHistory) + `_[0-9a-f]+)`)

// canaryLine is LORE.md's first line: the canary in an HTML comment that
// says what it is (bug hunt B3-18: the bare "AICODER:CANARY=…" marker
// meant nothing to a person opening the file).
func canaryLine(canary string) string {
	return "<!-- lore render stamp " + canary + " (schema v2): which render wrote this file; lore doctor and lore why-context read it -->\n"
}

// privateStampPrefix starts the stamp line of a private store file.
const privateStampPrefix = "<!-- lore:inputs "

// privateStampRe finds a private file's stamp.
var privateStampRe = regexp.MustCompile(`(?m)^<!-- lore:inputs ([0-9a-f]+) -->$`)

// origin is "<store>/<id>@<hlc>": where r came from and which version.
// The store is the attached source name (the repo store, or a shareable
// store's name in the committed stores.yaml), the same in every clone.
func (r renderRow) origin() string {
	return string(r.source) + "/" + r.ID.String() + "@" + r.HLC.String()
}

// inputDigest is the text the LORE.md stamp hashes besides the body: one
// line per rendered row's origin, sorted, and the settings that shape the
// text (warn_at only decides --check, so it is not one of them).
func inputDigest(rules []pinnedRule, hotfixes []pinnedHotfix, s contextSettings) string {
	lines := make([]string, 0, len(rules)+len(hotfixes)+1)
	for _, r := range rules {
		lines = append(lines, "rule "+r.Origin)
	}
	for _, h := range hotfixes {
		lines = append(lines, "hotfix "+h.Origin)
	}
	slices.Sort(lines)
	lines = append(lines, fmt.Sprintf("settings profile=%s budget=%d entry_max=%d", s.Profile, s.Budget, s.EntryMax))
	return strings.Join(lines, "\n")
}

// stampOf is the 16-hex hash of inputs and text.
func stampOf(inputs, text string) string {
	sum := sha256.Sum256([]byte(inputs + "\n\x00\n" + text))
	return hex.EncodeToString(sum[:])[:stampHexLen]
}

// renderCanary is LORE.md's canary: its stamp with the render-history
// prefix (rnd_<16 hex>, the form every reader and transcript knows).
func renderCanary(inputs, content string) string {
	return string(ids.PrefixRenderHistory) + "_" + stampOf(inputs, content)
}

// canaryIn is the canary of a LORE.md text ("" when it has none).
func canaryIn(text string) string {
	first, _, _ := strings.Cut(text, "\n")
	if m := canaryRe.FindStringSubmatch(first); m != nil {
		return m[1]
	}
	return ""
}

// privateStampLine is a private store file's stamp line.
func privateStampLine(stamp string) string { return privateStampPrefix + stamp + " -->" }

// withPrivateStamp puts the stamp of a private store file (its rows'
// origins, the internal budget and its text) on its second line.
func withPrivateStamp(text string, origins []string, budget int) string {
	o := slices.Clone(origins)
	slices.Sort(o)
	inputs := strings.Join(o, "\n") + fmt.Sprintf("\nsettings %s=%d", policy.KeyContextBudgetInternal, budget)
	head, rest, _ := strings.Cut(text, "\n")
	return head + "\n" + privateStampLine(stampOf(inputs, text)) + "\n" + rest
}

// privateStampIn is a private file's stamp ("" when it has none).
func privateStampIn(text string) string {
	if m := privateStampRe.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

// copyVerdict compares one stamped file with what render would write now.
// stampIn reads the stamp from a text; "" kind means it matches.
func copyVerdict(path, want string, stampIn func(string) string) (opsrender.CopyKind, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	switch {
	case os.IsNotExist(err):
		return opsrender.CopyMissing, nil
	case err != nil:
		return "", errs.Wrap(errs.BadPath, "read "+path, err).WithHint("check that the file can be read, then run lore render")
	}
	got := string(data)
	switch {
	case got == want:
		return "", nil
	case stampIn != nil && stampIn(got) == stampIn(want):
		return opsrender.CopyEdited, nil
	}
	return opsrender.CopyStale, nil
}

// copyMessage is the sentence of one rendered-file finding.
func copyMessage(kind opsrender.CopyKind, file, what string) string {
	switch kind {
	case opsrender.CopyMissing:
		return file + " is missing: " + what + " is not on disk"
	case opsrender.CopyEdited:
		return file + " was edited by hand since it was rendered: " + what + " no longer matches its rows (lore render replaces the edit)"
	case opsrender.CopyStale, opsrender.PointerOrphan, opsrender.PointerMissing, opsrender.PointerGenerated:
	}
	return file + " is stale: its rows or render settings changed since it was rendered, so " + what + " is out of date"
}

// localCopyMessage is copyMessage for a copy kept only on this machine:
// a missing one was never rendered here (a fresh clone, a new laptop),
// which is not something the person did wrong (B3-25).
func localCopyMessage(kind opsrender.CopyKind, file, what string) string {
	if kind == opsrender.CopyMissing {
		return file + " is not rendered yet on this machine (" + what + ")"
	}
	return copyMessage(kind, file, what)
}

// copiesOf compares the rendered files of the repo at root with plan p:
// LORE.md (out, as render was given it), LORE.full.md, the private store
// files, index.md and the tools' private import files. It writes nothing.
func (h *Host) copiesOf(ctx context.Context, root, out string, p *committedPlan) ([]opsrender.CopyFinding, error) {
	var found []opsrender.CopyFinding
	add := func(kind opsrender.CopyKind, file, what string) {
		if kind != "" {
			found = append(found, opsrender.CopyFinding{Kind: kind, File: file, Message: copyMessage(kind, file, what), Fix: renderFixCommand})
		}
	}
	outPath := out
	if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(root, filepath.FromSlash(out))
	}
	kind, err := copyVerdict(outPath, p.body, canaryIn)
	if err != nil {
		return nil, err
	}
	add(kind, filepath.ToSlash(out), "the summary agents load")
	if p.in.Settings.FullFile && kind != opsrender.CopyMissing {
		fullPath := filepath.Join(filepath.Dir(outPath), fullFileName)
		// A LORE.full.md lore did not write is the person's (render refuses
		// to replace it); it is no copy of the rows.
		if refuseForeignFull(fullPath) == nil {
			fk, ferr := copyVerdict(fullPath, p.full, nil)
			if ferr != nil {
				return nil, ferr
			}
			if fk == opsrender.CopyEdited {
				fk = opsrender.CopyStale
			}
			fullRel := filepath.ToSlash(filepath.Join(filepath.Dir(out), fullFileName))
			if fk == opsrender.CopyMissing {
				if rel, inside := fspath.Rel(root, fullPath); inside && !tracked(ctx, root, filepath.ToSlash(rel)) {
					// devco O-8: the repo never carried it (a migrated
					// repo, or one whose LORE.full.md was never added), so
					// a fresh clone has nothing to compare: a note, not a
					// failure, naming how to share it
					found = append(found, untrackedFullFinding(fullRel))
					fk = ""
				}
			}
			add(fk, fullRel, "the full fallback file")
		}
	}
	priv, err := h.privateCopies(ctx, root)
	if err != nil {
		return nil, err
	}
	return append(found, priv...), nil
}

// untrackedFullFinding is the note for a LORE.full.md that is not on
// disk and that git does not track (devco O-8): the clone never carried
// it, so lore render --check and doctor do not fail on it (Local); the
// fix renders it and adds it to git so later clones carry it.
func untrackedFullFinding(rel string) opsrender.CopyFinding {
	return opsrender.CopyFinding{
		Kind:    opsrender.CopyMissing,
		File:    rel,
		Message: rel + " is not in this checkout and git does not track it (the full fallback file was never committed)",
		Fix:     renderFixCommand + " && git add " + rel,
		Local:   true,
	}
}

// fixIDsCommand is the fix of a private render that waits for its
// store's sto_ id (a v0.1.17 marker): `lore fix` migrates, then renders.
const fixIDsCommand = "lore fix"

// privateCopies compares the private render of the repo at root (row 11)
// with what render would write now.
func (h *Host) privateCopies(ctx context.Context, root string) ([]opsrender.CopyFinding, error) {
	if h.app == nil {
		return nil, nil
	}
	pp, err := h.planPrivate(ctx, root)
	if err != nil {
		return nil, err
	}
	var found []opsrender.CopyFinding
	if len(pp.stores) > 0 {
		for _, f := range pp.files {
			stampIn := privateStampIn
			what := "the private render of an internal store"
			if filepath.Base(f.path) == privateIndexFile {
				stampIn, what = nil, "the private render's index"
			}
			kind, verr := copyVerdict(f.path, f.body, stampIn)
			if verr != nil {
				return nil, verr
			}
			if kind == opsrender.CopyEdited && stampIn == nil {
				kind = opsrender.CopyStale
			}
			if kind == "" {
				continue
			}
			file := h.redact(f.path)
			msg, fix := localCopyMessage(kind, file, what), renderFixCommand
			if stem := strings.TrimSuffix(filepath.Base(f.path), privateFileExt); strings.HasPrefix(stem, privateNoIDPrefix) {
				// B4-17: a store with a v0.1.17 marker has no sto_ id yet;
				// `lore fix` gives it one and render writes sto_<id>.md, so
				// naming name-<store>.md would name a file that never exists
				file = h.redact(pp.dir)
				msg = "the private render of store " + pp.sourcesOf(stem) + " is not in " + file + " yet: `lore fix` gives the store its id, then renders it as sto_<id>.md"
				fix = fixIDsCommand
			}
			found = append(found, opsrender.CopyFinding{Kind: kind, File: file, Message: msg, Fix: fix, Local: true})
		}
	}
	for _, dir := range pp.leftoverFolders() {
		file := h.redact(dir)
		found = append(found, opsrender.CopyFinding{Kind: opsrender.CopyStale, File: file, Local: true, Fix: renderFixCommand,
			Message: file + " is an earlier private render folder of this repo (named by its project id before its repo id arrived, or by an earlier name); lore render removes it and keeps " + h.redact(pp.dir)})
	}
	for _, l := range pp.locals {
		if l.in == l.out {
			continue
		}
		kind, what := opsrender.CopyStale, "the file with this machine's lore import lines"
		if l.in == "" {
			kind = opsrender.CopyMissing
		}
		found = append(found, opsrender.CopyFinding{Kind: kind, File: l.rel, Message: localCopyMessage(kind, l.rel, what), Fix: renderFixCommand, Local: true})
	}
	return found, nil
}

// pointerCopies is row 12: the tool files against context.targets (the
// source). Only a repo whose targets come from its context.targets row is
// compared; a pointer file is never removed (it may hold the person's own
// lines), so an orphan's fix keeps it listed and the message says how to
// drop it by hand.
func pointerCopies(ctx context.Context, root string, pick targetPick) []opsrender.CopyFinding {
	if pick.sel.Reason != toolprofile.ReasonSetting {
		return append(chosenPointerCopies(ctx, root, pick), localPointerCopies(root, pick)...)
	}
	names := make([]string, 0, len(pick.targets))
	var found []opsrender.CopyFinding
	// devco:D-856 (D-500): a private project's tracked tool files never get
	// the pointer (render skips them and says how the tool reads the notes),
	// so "fix: lore render" for one changed nothing and doctor stayed degraded
	private := !wire.RepoMayHoldLoreFiles(ctx, root)
	for _, t := range pick.targets {
		names = append(names, t.profile.Name)
		if !t.profile.HasPointerFile() || private {
			continue
		}
		if (rootProbe{root: root}).State(t.profile.PointerFile) == toolprofile.FileWired {
			continue
		}
		if banner := generatedBannerOf(root, t.profile.PointerFile); banner != "" {
			// devco L-13: render leaves a file another tool generates as it
			// is (D-2), so "fix: lore render" looped forever; name the
			// steps that do clear it, as render's own skip note does. When
			// another listed file already carries the pointer, the note
			// names it and offers no command (devco J-3: never "wire
			// another file" once one is wired).
			carriers := wiredPointerFiles(root, pick.targets, t.profile.PointerFile)
			fix := ""
			if len(carriers) == 0 {
				fix = generatedFixCommand(t.profile.Name)
			}
			found = append(found, opsrender.CopyFinding{Kind: opsrender.PointerGenerated, File: t.profile.PointerFile,
				Message: fmt.Sprintf("%s has no lore pointer: %s", t.profile.PointerFile,
					generatedSkipReason(banner, t.profile.Name, LoreMDRel, carriers)),
				Fix: fix})
			continue
		}
		if rule, ign := ignoredBy(ctx, root, t.profile.PointerFile); ign {
			// devco:S-2: an ignored pointer file is never in a clone, so a
			// bare "lore render" fixed this clone only and the finding came
			// back in every fresh one. Local: CI's render --check, which
			// judges committed files, notes it instead of failing.
			found = append(found, opsrender.CopyFinding{Kind: opsrender.PointerMissing, File: t.profile.PointerFile, Local: true,
				Message: fmt.Sprintf("%s has no lore pointer: %s", t.profile.PointerFile, ignoredPointerText(t.profile.PointerFile, t.profile.Name, rule)),
				Fix:     renderFixCommand})
			continue
		}
		found = append(found, opsrender.CopyFinding{Kind: opsrender.PointerMissing, File: t.profile.PointerFile,
			Message: fmt.Sprintf("%s has no lore pointer, but %s lists %s, so %s does not load %s",
				t.profile.PointerFile, policy.KeyContextTargets, t.profile.Name, t.profile.Name, LoreMDRel),
			Fix: renderFixCommand})
	}
	for _, p := range pick.sel.Unlisted {
		keep := strings.Join(append(slices.Clone(names), p.Name), ",")
		found = append(found, opsrender.CopyFinding{Kind: opsrender.PointerOrphan, File: p.PointerFile,
			Message: fmt.Sprintf("%s carries lore's pointer, but %s (%s) does not list %s, so render no longer keeps it up to date; keep it with the fix, or delete the lore:pointer block from %s by hand (lore never removes it for you)",
				p.PointerFile, policy.KeyContextTargets, strings.Join(names, ","), p.Name, p.PointerFile),
			Fix: "lore policy set --key " + string(policy.KeyContextTargets) + " --value " + keep + " --yes"})
	}
	return found
}

// chosenPointerCopies are the pointer files of a repo with no
// context.targets row that render chose (its wired, found or setup tools)
// and would wire, but that lack lore's pointer: lore fix renders exactly
// when lore render would write them (devco:D-1169; before, fix said
// "current" and the next render changed a tracked file). A private
// project's tracked tool files and a file another tool generates are left
// alone, as render leaves them.
func chosenPointerCopies(ctx context.Context, root string, pick targetPick) []opsrender.CopyFinding {
	if !wire.RepoMayHoldLoreFiles(ctx, root) {
		return nil
	}
	var found []opsrender.CopyFinding
	for _, t := range pick.targets {
		p := t.profile
		if !p.HasPointerFile() || (rootProbe{root: root}).State(p.PointerFile) == toolprofile.FileWired || generatedBannerOf(root, p.PointerFile) != "" {
			continue
		}
		found = append(found, opsrender.CopyFinding{Kind: opsrender.PointerMissing, File: p.PointerFile,
			Message: fmt.Sprintf("%s has no lore pointer, but render wires %s here, so %s does not load %s yet",
				p.PointerFile, p.Name, p.Name, LoreMDRel),
			Fix: renderFixCommand})
	}
	return found
}

// localPointerCopies are the ignored tool files (targetPick.ignoredLocal,
// devco:D-1174) of a repo with no
// context.targets row (Selection.Local) that lack lore's pointer: render
// wires them on this machine only (devco:D-1169), so lore fix runs the
// render that does, as lore render would. A file another tool generates is
// left alone, as render leaves it (D-2).
func localPointerCopies(root string, pick targetPick) []opsrender.CopyFinding {
	var found []opsrender.CopyFinding
	for _, p := range pick.ignoredLocal() {
		if (rootProbe{root: root}).State(p.PointerFile) != toolprofile.FilePresent || generatedBannerOf(root, p.PointerFile) != "" {
			continue
		}
		found = append(found, opsrender.CopyFinding{Kind: opsrender.PointerMissing, File: p.PointerFile, Local: true,
			Message: fmt.Sprintf("%s has no lore pointer: git ignores it, so lore wires it on this machine only and %s does not load %s here yet",
				p.PointerFile, p.Name, LoreMDRel),
			Fix: renderFixCommand})
	}
	return found
}

// renderedCopies is the doctor's view (opsrender.CopyChecker): every
// rendered file and pointer file of the repo at root against its source.
// A repo that never rendered (neither .lore/LORE.md nor LORE.full.md) has
// none.
//
// devco:D-1179 (bug hunt H-440): a repo that git-ignores .lore/LORE.md and
// commits LORE.full.md has the ignored file on some machines only; asking
// for LORE.md alone made lore fix refresh the committed LORE.full.md on a
// machine that had rendered once and leave it stale on a fresh clone.
func (h *Host) renderedCopies(ctx context.Context, root string) ([]opsrender.CopyFinding, error) {
	if !slices.ContainsFunc(renderFileRels, func(rel string) bool {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		return err == nil
	}) {
		return nil, nil
	}
	projectID, err := h.projectID(ctx)
	if err != nil {
		return nil, err
	}
	p, err := h.planCommitted(ctx, projectID, root, nil, nil)
	if err != nil {
		return nil, err
	}
	found, err := h.copiesOf(ctx, root, LoreMDRel, p)
	if err != nil {
		return nil, err
	}
	return append(found, pointerCopies(ctx, root, p.pick)...), nil
}

// splitLocalCopies splits found into the copies a clone carries (tracked)
// and those kept only on this machine (Local: the private render, a
// tool's untracked import file), keeping their order.
func splitLocalCopies(found []opsrender.CopyFinding) (tracked, local []opsrender.CopyFinding) {
	for _, f := range found {
		if f.Local {
			local = append(local, f)
		} else {
			tracked = append(tracked, f)
		}
	}
	return tracked, local
}

// staleError is render --check's refusal for out-of-date copies (nil when
// there are none). DECISION OV18-1: a failed check is E_REFUSED.
func staleError(found []opsrender.CopyFinding) error {
	if len(found) == 0 {
		return nil
	}
	parts := make([]string, 0, len(found))
	for _, f := range found {
		parts = append(parts, f.Message)
	}
	what := "a rendered file is"
	if len(found) > 1 {
		what = fmt.Sprintf("%d rendered files are", len(found))
	}
	return errs.New(errs.Refused, what+" out of date: "+strings.Join(parts, "; ")).
		WithHint("run `lore render` to write them from the rows again")
}

// rerenderStaleQuiet re-renders .lore/LORE.md and LORE.full.md (no
// pointer files, no output) after a sync when LORE.md's stamp no longer
// matches its rows: the sync brought rows in, or rows were added since the
// last render. Only
// for a project that renders, run from its root; a failure is a warning,
// never a failed sync. A tracked render that matches the index is
// rewritten only when this clone's row files already hold uncommitted
// writes, and the repo is not a client repo (B-8, B-11, devco:K-8): a
// sync on a clean tree changes no tracked file, even one that brought
// rows in (a store's, a teammate's live writes), because a dirty
// committed render makes the next `git pull --rebase` refuse ("You have
// unstaged changes"); the committed render catches up in the next commit
// that carries row files (CommitRender) or on `lore render`. In a client
// repo the committed render is the client's (render_auto.go).
func (h *Host) rerenderStaleQuiet(ctx context.Context, root string) {
	out := filepath.Join(root, filepath.FromSlash(LoreMDRel))
	if _, err := os.Stat(out); err != nil {
		return
	}
	cwd, err := os.Getwd()
	if err != nil || filepath.Clean(cwd) != filepath.Clean(root) {
		return
	}
	if _, busy := wire.GitOpRunning(ctx, root); busy && renderTracked(ctx, root) {
		return // devco:Q-15: heldStaleNotice names the operation instead
	}
	if h.RenderHeld(ctx, root) {
		if client, cerr := h.repoIsClient(ctx); !rowsUncommitted(ctx, root) || client || cerr != nil {
			return
		}
	}
	projectID, err := h.projectID(ctx)
	if err != nil {
		return
	}
	p, err := h.planCommitted(ctx, projectID, root, nil, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, h.decor.warn(syncLogPrefix+"check "+LoreMDRel+" against its rows: "+err.Error()))
		return
	}
	// Only a stale stamp re-renders: a file edited by hand (stamp current)
	// is left for the doctor to name, never overwritten behind a sync.
	if kind, err := copyVerdict(out, p.body, canaryIn); err != nil || kind != opsrender.CopyStale {
		return
	}
	rf := &renderFlags{outPath: LoreMDRel, noPointer: true, quiet: true}
	if err := h.runRender(ctx, rf); err != nil {
		fmt.Fprintln(os.Stderr, h.decor.warn(syncLogPrefix+"re-render "+LoreMDRel+": "+err.Error()))
	}
}

// rerenderUntrackedQuiet is rerenderStaleQuiet for a write and a session
// start (devco:D-936, bug hunt H-197): only a render git does not track is
// rewritten. A write always leaves uncommitted row files, so the sync's
// hold (a clean committed render) never applied and every write rewrote a
// committed .lore/LORE.md and created a LORE.full.md the repo never had:
// `lore migrate run`'s one printed commit (git add .lore/data && git
// commit) then left both behind. A committed render is the commit's to
// refresh: lore's pre-commit hook re-renders it into the commit that
// carries the row files (CommitRender, D-759), so nothing outside what the
// write names changes in the work tree.
func (h *Host) rerenderUntrackedQuiet(ctx context.Context, root string) {
	if renderTracked(ctx, root) {
		return
	}
	h.rerenderStaleQuiet(ctx, root)
}

// heldStaleNotice is HeldStaleNotice. It runs after rerenderStaleQuiet:
// a render that sync could rewrite was rewritten, so a stale render here
// is one rerenderStaleQuiet kept (held, clean row files, not a client
// repo, whose committed render is the client's).
func (h *Host) heldStaleNotice(ctx context.Context, root string) string {
	out := filepath.Join(root, filepath.FromSlash(LoreMDRel))
	if _, err := os.Stat(out); err != nil {
		return ""
	}
	if cwd, err := os.Getwd(); err != nil || filepath.Clean(cwd) != filepath.Clean(root) {
		return ""
	}
	gop, busy := wire.GitOpRunning(ctx, root)
	busy = busy && renderTracked(ctx, root)
	if !busy && !h.RenderHeld(ctx, root) {
		return ""
	}
	if client, cerr := h.repoIsClient(ctx); client || cerr != nil {
		return ""
	}
	projectID, err := h.projectID(ctx)
	if err != nil {
		return ""
	}
	p, err := h.planCommitted(ctx, projectID, root, nil, nil)
	if err != nil {
		return ""
	}
	if kind, err := copyVerdict(out, p.body, canaryIn); err != nil || kind != opsrender.CopyStale {
		return ""
	}
	if busy {
		return syncLogPrefix + gitOpHeldLine(gop)
	}
	return syncLogPrefix + LoreMDRel + " is behind its rows (rows that reached this clone since it was committed); it stays as committed so your next git pull works. It catches up with your next commit that carries row files, or run lore render and commit it."
}

// gitOpHeldLine is the sentence a sync or `lore render` prints when it
// left the tracked render files as they are because a git operation is
// stopped in the work tree (devco:Q-15): what is running, why the files
// stay, and what to run after.
func gitOpHeldLine(op wire.GitOp) string {
	return "a git " + op.Name + " is in progress in this clone, so " + LoreMDRel + " and the other tracked files lore renders stay as they are (a changed tracked file would stop it); finish it with " + op.End + ", then run lore render and commit the result."
}

// renderTracked reports whether git tracks any render file of the project
// at root (LORE.md, LORE.full.md).
func renderTracked(ctx context.Context, root string) bool {
	for _, rel := range renderFileRels {
		if tracked(ctx, root, rel) {
			return true
		}
	}
	return false
}

// generatedBannerOf is the "generated file" banner of the repo's tool file
// rel ("" when the file is missing, unreadable or has none).
func generatedBannerOf(root, rel string) string {
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		return ""
	}
	return toolprofile.GeneratedBanner(string(b))
}

// wiredPointerFiles are the pointer files of targets, other than skip,
// that already carry lore's pointer: where an agent reaches .lore/LORE.md
// while a generated file is left alone.
func wiredPointerFiles(root string, targets []contextTarget, skip string) []string {
	var out []string
	for _, t := range targets {
		f := t.profile.PointerFile
		if !t.profile.HasPointerFile() || f == skip || slices.Contains(out, f) {
			continue
		}
		if (rootProbe{root: root}).State(f) == toolprofile.FileWired {
			out = append(out, f)
		}
	}
	return out
}

// generatedFixCommand is the doctor's fix of a pointer file another tool
// generates: wire another tool file render can write (AGENTS.md), never
// lore render alone, which skips the generated file again.
func generatedFixCommand(profile string) string {
	if profile == toolprofile.NameCodex {
		return "lore render --add-target <profile>"
	}
	return "lore render --add-target " + toolprofile.NameCodex
}
