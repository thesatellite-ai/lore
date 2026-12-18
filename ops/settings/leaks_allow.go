package settings

// leaks_allow.go — `lore leaks allow` (#129): an allow for a text-rule
// finding, for public text (approved product wording) that an internal
// note quotes verbatim; also for a metadata value (#138) and for a row id
// a file names on purpose (#261, --phrase <the --note id>), and for a
// roster member's address meant to be in a file (devco:D-1121, --note the
// person's actor row, --phrase the address). The entry is a secret_allows row with rule_id
// internal-note (leakcheck.TextAllowRule), written in the note's OWN store
// (never the client repo): row_id the note, match_hash the PassageHash of
// the exact passage, path the one repo file when narrowed, reason required,
// its author the row's created_by. `lore secrets allow list` lists it,
// `lore secrets allow rm` removes it, `lore check leaks` names it when it
// lets a passage through, and `lore doctor` lists every one.

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/ops/internal/bulk"
	"github.com/thesatellite-ai/lore/ops/internal/lookup"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// OpLeaksAllow is `lore leaks allow`.
const OpLeaksAllow = "leaks.allow"

// LeaksAllowIn is the input of leaks.allow.
type LeaksAllowIn struct {
	// Note is arg 0 (a quiet positional, shown as --note everywhere) so
	// the by-id lookup finds a note in a folder of the org's stores this
	// repo does not attach, as `lore show <id>` does (#265): the leak guard
	// indexes every folder of the org and names such notes. It takes a
	// typed row id only, never a name, so it needs no --store: the id finds
	// its store (WW by-name rule, devco:D-615), and the allow is always
	// written in the note's own store.
	Note string `json:"note,omitempty" arg:"0" flag:"note" desc:"the row id the refusal prints: the internal note the passage is quoted from, or the row whose metadata value it is (found by id in any folder of the org's stores, as lore show finds it; the allow is kept in that row's store)"`
	// Phrase or MatchHash names the one passage: the exact text, or the
	// hash a refused commit prints. Only the hash is stored.
	Phrase    string `json:"phrase,omitempty" flag:"phrase" desc:"the exact public passage (only its hash is stored), the --note id itself to allow that row id named in a file, or the roster address of the --note actor to allow that address in a file"`
	MatchHash string `json:"match_hash,omitempty" flag:"match-hash" desc:"the passage hash a refused commit or push prints, instead of --phrase"`
	File      string `json:"file,omitempty" flag:"file" desc:"allow the passage only in this repo file (default: anywhere)"`
	Reason    string `json:"reason" flag:"reason" desc:"why the passage is public (required; lore doctor and lore check leaks show it)"`
	// FromRefusal approves every passage the repo's last leak refusal
	// listed, with the one reason (#226), instead of one --note per line.
	FromRefusal bool `json:"from_refusal,omitempty" flag:"from-refusal" desc:"allow every passage the last refused commit, push or write of this repo listed, all with --reason (instead of --note and --match-hash)"`
}

// RefusalKeeper is the optional Env upgrade (wire.App) for `lore leaks
// allow --from-refusal`: the repo's last leak refusal, and forgetting it
// once approved.
type RefusalKeeper interface {
	LastLeakRefusal(ctx context.Context) (leakcheck.Refusal, bool, error)
	ForgetLeakRefusal(ctx context.Context) error
}

func (o ops) leaksOps() []op.Entry {
	return []op.Entry{
		op.Define(op.Spec{Name: OpLeaksAllow, Summary: "Allow one public passage an internal note quotes verbatim, one public metadata value of a row, a row id named in a file on purpose, or a roster member's address meant to be in a file (a text, exact-token, key-pair, row-id or roster-email finding)", Permission: op.PermWrite,
			Access: op.AccessWrite, Errors: writeErrors, Examples: []op.Example{{Title: "ship approved banner wording a decision quotes",
				CLI: `lore leaks allow --note dec_0c3a --file copy.txt --phrase "Your order has been received and a support agent will contact you soon." --reason "approved public copy"`},
				{Title: "keep a provenance line that names its own row", CLI: `lore leaks allow --note prm_7d21 --phrase prm_7d21 --file docs/weekly-review.md --reason "provenance: the prompt row this file was built from"`},
				{Title: "allow every passage the last refusal listed", CLI: `lore leaks allow --from-refusal --reason "kept rows of this client repo; the text was already here"`}}}, o.leaksAllow),
	}
}

// leaksAllow writes one text allow in the note's own store.
func (o ops) leaksAllow(ctx context.Context, in LeaksAllowIn) (RowOut, error) {
	if strings.TrimSpace(in.Reason) == "" {
		return RowOut{}, errs.New(errs.InvalidInput, "leaks allow: --reason is required (why the passage is public)")
	}
	if in.FromRefusal {
		return o.leaksAllowRefusal(ctx, in)
	}
	if strings.TrimSpace(in.Note) == "" {
		return RowOut{}, errs.New(errs.InvalidInput, "leaks allow: give --note <the id the refusal names> with --phrase or --match-hash, or --from-refusal for every passage the last refusal listed").
			WithHint(`the refusal prints the exact lore leaks allow line; lore leaks allow --from-refusal --reason "<why it is public>" allows all of them`)
	}
	phrase, hashText := strings.TrimSpace(in.Phrase), strings.TrimSpace(in.MatchHash)
	if (phrase == "") == (hashText == "") {
		return RowOut{}, errs.New(errs.InvalidInput, "leaks allow: give --phrase <the passage> or --match-hash <n>, one of them").
			WithHint("the refused commit prints the exact lore leaks allow line with its --match-hash")
	}
	noteID, err := ids.ParseAny(strings.TrimSpace(in.Note))
	if err != nil {
		return RowOut{}, lookup.BadID("leaks allow: "+quote(in.Note)+" is not a row id (--note takes the id the refusal names)", err)
	}
	var hash uint32
	address := phrase != "" && leakcheck.IsEmail(phrase)
	rowName := phrase != "" && leakcheck.IsRowID(phrase)
	if rowName && phrase != noteID.String() {
		return RowOut{}, errs.New(errs.InvalidInput, "leaks allow: --phrase "+phrase+" is a row id but --note is "+noteID.String()+"; to allow a row id named in a file, give that id to both").
			WithHint("lore leaks allow --note " + phrase + " --phrase " + phrase + " --file <path> --reason \"<why it is named there>\"")
	}
	if rowName {
		// #261: the passage is the id of --note itself, named in a file on
		// purpose (a provenance line); the id rule blocks it whatever its
		// length, so it is allowed by its RowNameHash, not as words
		hash = leakcheck.RowNameHash(phrase)
	} else if address {
		// devco:D-1121: a roster member's address meant to be in a file
		// (a config owner line); --note is the person's actor row, and the
		// email rule blocks the address whatever its length
		hash = leakcheck.EmailHash(phrase)
	} else if phrase != "" {
		words := leakcheck.Words(phrase)
		if len(words) < leakcheck.MinRunWords {
			return RowOut{}, errs.New(errs.InvalidInput, fmt.Sprintf("leaks allow: the passage has %d words; the check only blocks %d or more in a row, so it needs no allow", len(words), leakcheck.MinRunWords))
		}
		hash = leakcheck.PassageHash(words)
	} else {
		n, perr := strconv.ParseUint(hashText, 10, 32)
		if perr != nil {
			return RowOut{}, errs.New(errs.InvalidInput, "leaks allow: --match-hash "+quote(hashText)+" is not the number a refusal prints")
		}
		hash = uint32(n)
	}
	src, r, err := o.env.Get(ctx, engine.Ref{ID: noteID})
	if err != nil {
		return RowOut{}, err
	}
	if r.Deleted {
		return RowOut{}, errs.New(errs.NotFound, noteID.String()+" is deleted")
	}
	if address && !noteQuotes(r, leakcheck.Words(phrase)) {
		return RowOut{}, errs.New(errs.InvalidInput, "leaks allow: "+noteID.String()+" does not hold the address "+phrase+", so it cannot block it").
			WithHint("--note takes the actor id the refusal prints beside the address, or use the --match-hash it prints")
	}
	if phrase != "" && !rowName && !address && !noteQuotes(r, leakcheck.Words(phrase)) {
		return RowOut{}, errs.New(errs.InvalidInput, "leaks allow: "+noteID.String()+" does not hold that passage word for word, so it cannot block it").
			WithHint("copy the passage as the note has it, or use the --match-hash the refusal prints")
	}
	path := ""
	if strings.TrimSpace(in.File) != "" {
		fa, ok := o.env.(FileAllower)
		if !ok {
			return RowOut{}, errs.New(errs.Unsupported, "leaks allow --file: not available here")
		}
		if path, err = fa.RepoFilePath(ctx, in.File); err != nil {
			return RowOut{}, err
		}
	}
	w, err := o.writeTextAllow(ctx, src, noteID, hash, path, strings.TrimSpace(in.Reason))
	if err != nil {
		return RowOut{}, err
	}
	where := "anywhere"
	if path != "" {
		where = "in " + path
	}
	if rowName {
		return RowOut{ID: w.Row.ID.String(), Store: string(src),
			Human: fmt.Sprintf("✓ %s: the id %s may be named %s (%s), saved in %s with the row; lore sync shares it, lore secrets allow rm --id %s removes it\n",
				short(w.Row.ID), noteID.String(), where, strings.TrimSpace(in.Reason), o.place(src), w.Row.ID.String())}, nil
	}
	return RowOut{ID: w.Row.ID.String(), Store: string(src),
		Human: fmt.Sprintf("✓ %s: this passage of %s may ship %s (%s), saved in %s with the note; lore sync shares it, lore secrets allow rm --id %s removes it\n",
			short(w.Row.ID), noteID.String(), where, strings.TrimSpace(in.Reason), o.place(src), w.Row.ID.String())}, nil
}

// writeTextAllow writes one text allow of note noteID in its store src:
// the passage hash, the file it is narrowed to ("" anywhere), the reason.
func (o ops) writeTextAllow(ctx context.Context, src store.Source, noteID ids.AnyID, hash uint32, path, reason string) (engine.Written, error) {
	fields := map[string]value.Value{aHash: value.Int(int64(hash))}
	if err := optTexts(fields, map[string]string{aField: textAllowField, aRuleID: leakcheck.TextAllowRule, aReason: reason, aPath: path}); err != nil {
		return engine.Written{}, err
	}
	var err error
	if fields[aRowID], err = ref(noteID); err != nil {
		return engine.Written{}, err
	}
	return o.env.Create(ctx, src, schema.TableSecretAllows, fields)
}

// textAllowField is the field a text allow names: the passage may be in
// any text field of the note. No secret allow names it, so the secret
// scanner never matches a text allow.
const textAllowField = "text"

// noteQuotes reports whether one text field of r holds words in a row.
func noteQuotes(r row.Row, words []string) bool {
	want := strings.Join(words, " ")
	for _, v := range r.Fields {
		switch v.(type) {
		case value.Text, value.JSON:
			if strings.Contains(" "+strings.Join(leakcheck.Words(v.String()), " ")+" ", " "+want+" ") {
				return true
			}
		}
	}
	return false
}

// leaksAllowRefusal is `lore leaks allow --from-refusal` (#226): one allow
// per passage the repo's last leak refusal listed, each exactly what its
// printed `lore leaks allow --note … --match-hash … [--file …]` line would
// write, under one batch and one reason. It lists what it approves, asks
// first when that is more than the preview count, skips a passage already
// allowed, and forgets the refusal once approved.
func (o ops) leaksAllowRefusal(ctx context.Context, in LeaksAllowIn) (RowOut, error) {
	if strings.TrimSpace(in.Note+in.Phrase+in.MatchHash+in.File) != "" {
		return RowOut{}, errs.New(errs.InvalidInput, "leaks allow --from-refusal: takes only --reason; it reads the notes, hashes and files from the last refusal").
			WithHint("for one passage: lore leaks allow --note <id> --match-hash <n> --reason \"<why it is public>\"")
	}
	rk, ok := o.env.(RefusalKeeper)
	if !ok {
		return RowOut{}, errs.New(errs.Unsupported, "leaks allow --from-refusal: not available here")
	}
	ref, ok, err := rk.LastLeakRefusal(ctx)
	if err != nil {
		return RowOut{}, err
	}
	if !ok {
		return RowOut{}, errs.New(errs.NotFound, "leaks allow --from-refusal: this repo has no leak refusal to approve (none kept, or the last one is approved already)").
			WithHint("run the refused git commit, git push or lore command again here, then lore leaks allow --from-refusal --reason \"<why it is public>\"")
	}
	type planned struct {
		p    leakcheck.RefusedPassage
		note ids.AnyID
		src  store.Source
	}
	var todo []planned
	var b strings.Builder
	skipped := 0
	for _, p := range ref.Passages {
		noteID, perr := ids.ParseAny(p.Note)
		if perr != nil {
			return RowOut{}, lookup.BadID("leaks allow --from-refusal: the refusal names "+quote(p.Note)+", not a row id; run the refused command again", perr)
		}
		src, r, gerr := o.env.Get(ctx, engine.Ref{ID: noteID})
		if gerr != nil || r.Deleted {
			fmt.Fprintf(&b, "  skipped %s: %s is gone, nothing to allow\n", p.At, p.Note)
			skipped++
			continue
		}
		if p.File != "" {
			// H-310 (#231): the refusal keeps the file as the commit check
			// names it, relative to the repo top, which is the key the check
			// compares with; read from the working directory it named
			// another file in a lore project in a subfolder of the repo.
			rel, perr := refusalFile(p.File)
			if perr != nil {
				return RowOut{}, perr
			}
			p.File = rel
		}
		have, herr := o.hasTextAllow(ctx, src, p)
		if herr != nil {
			return RowOut{}, herr
		}
		if have {
			fmt.Fprintf(&b, "  already allowed %s (%s)\n", p.At, p.Note)
			skipped++
			continue
		}
		todo = append(todo, planned{p: p, note: noteID, src: src})
	}
	out := RowOut{IDs: []string{}}
	if len(todo) > 0 {
		items := make([]bulk.Item, 0, len(todo))
		for _, t := range todo {
			items = append(items, bulk.Item{ID: t.p.Note, Label: refusedLabel(t.p)})
		}
		if err = bulk.Preview(ctx, o.env, todo[0].src, "leaks allow --from-refusal", items); err != nil {
			return RowOut{}, err
		}
		bctx, bid, berr := bulk.Begin(ctx, bulk.KindSecrets)
		if berr != nil {
			return RowOut{}, berr
		}
		out.Batch = bid.String()
		for i, t := range todo {
			w, werr := o.writeTextAllow(bctx, t.src, t.note, t.p.Hash, t.p.File, strings.TrimSpace(in.Reason))
			if werr != nil {
				return RowOut{}, errors.Join(werr, errs.New(errs.Internal, "leaks allow --from-refusal: stopped after "+strconv.Itoa(i)+" of "+strconv.Itoa(len(todo))+
					"; the allows written are in batch "+out.Batch+" (undo: lore batch undo --id "+out.Batch+")"))
			}
			out.IDs = append(out.IDs, w.Row.ID.String())
			if out.ID == "" {
				out.ID, out.Store = w.Row.ID.String(), string(t.src)
			}
			fmt.Fprintf(&b, "  ✓ %s  %s\n", short(w.Row.ID), refusedLabel(t.p))
		}
	}
	if err = rk.ForgetLeakRefusal(ctx); err != nil {
		return RowOut{}, err
	}
	head := fmt.Sprintf("✓ allowed %d passage(s) the last %s refusal listed (%s)", len(todo), ref.Where, strings.TrimSpace(in.Reason))
	if out.Batch != "" {
		head += "; batch " + out.Batch + " (undo: lore batch undo --id " + out.Batch + ")"
	}
	if skipped > 0 {
		head += fmt.Sprintf("; %d skipped", skipped)
	}
	out.Human = head + ":\n" + b.String() + "run the refused command again; lore sync shares the allows with the notes\n"
	return out, nil
}

// refusedLabel is one passage of a refusal as --from-refusal lists it.
func refusedLabel(p leakcheck.RefusedPassage) string {
	what := "a passage of " + p.Note
	switch {
	case p.Address:
		what = "the address of " + p.Note // devco:D-1121: a roster member's address
	case p.Rule == leakcheck.RuleID:
		what = "the id " + p.Note // #261: a row id named on purpose
	case p.Words > 0:
		what = fmt.Sprintf("%d words of %s", p.Words, p.Note)
	}
	where := "anywhere"
	if p.File != "" {
		where = "in " + p.File
	}
	return what + " (at " + p.At + ") may ship " + where
}

// hasTextAllow reports whether src already holds the allow p would write
// (same note, hash and path), so approving one refusal twice adds nothing.
func (o ops) hasTextAllow(ctx context.Context, src store.Source, p leakcheck.RefusedPassage) (bool, error) {
	rs, err := o.env.List(ctx, src, schema.TableSecretAllows)
	if err != nil {
		return false, err
	}
	for _, r := range rs {
		if r.Deleted || text(r, aRuleID) != leakcheck.TextAllowRule || text(r, aPath) != p.File {
			continue
		}
		if rid, ok := r.Fields[aRowID].(value.Ref); !ok || rid.String() != p.Note {
			continue
		}
		if n, ok := r.Fields[aHash].(value.Number); ok && strings.TrimSpace(n.String()) == strconv.FormatUint(uint64(p.Hash), 10) {
			return true, nil
		}
	}
	return false, nil
}

// refusalFile is the repo-top relative slash path a kept refusal names, as
// the allow stores it. A refusal file is written by lore, so an absolute or
// escaping path means it was edited by hand: refused, never followed.
func refusalFile(p string) (string, error) {
	c := path.Clean(filepath.ToSlash(p))
	if path.IsAbs(c) || filepath.IsAbs(p) || c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return "", errs.New(errs.InvalidInput, "leaks allow --from-refusal: the last refusal names "+quote(p)+", not a file in this repo").
			WithHint("run the refused git commit or git push again, then lore leaks allow --from-refusal --reason \"<why it is public>\"")
	}
	return c, nil
}
