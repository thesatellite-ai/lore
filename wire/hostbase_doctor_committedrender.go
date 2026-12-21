package wire

// hostbase_doctor_committedrender.go — `lore doctor` in a repo that
// commits its rendered files and is linked to a store folder, where a
// setting that shapes those files is set in the folder only
// (devco:D-1178, bug hunt H-439).
//
//	repo with a .lore folder (HasCommittedRender), linked to a folder
//	  each live policies row of the folder whose key shapes the committed
//	  render (policy.ShapesCommittedRender) and whose key the repo's own
//	  rows do not set
//	    ─▶ one doctor warning naming the keys and the command that sets
//	       them in the repo (`lore render --add-target` for context.targets,
//	       `lore policy set --to repo` for the others); never written by
//	       --fix: `lore fix` runs it on every machine, and a value only
//	       this machine reads must not change the committed files here
//	       alone (D-1175)
//
// Why: the committed render reads these keys from the repo's own rows only
// (CommittedPolicy, D-1175/D-1178), so a value a move by an older lore
// (`lore store adopt --move`, `lore doctor --fix` of D-736) took to the
// folder no longer chooses the committed files. Copying it back gives
// every clone the render the repo had before the move.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// doctorFolderOnlyRenderWarning is the doctor line; %[1]s lists the
// keys, %[2]s is the linked folder, %[3]s the command that copies them.
const doctorFolderOnlyRenderWarning = "%[2]s sets %[1]s but this repo does not; these settings shape the repo's committed files (.lore/LORE.md, its pointer and rule files), which read the repo's own settings only so every clone renders them the same, so the folder's value is not used for them. Copy them into the repo (then commit .lore/data) with: %[3]s"

// folderOnlyRenderRows are the live policies rows of the linked folder
// whose committed-render key the repo's own rows do not set,
// sorted by key, and the folder's --to name. rows is empty when the check
// does not apply (no committed
// render, no own link, or the folder is not open in this command).
func (a *App) folderOnlyRenderRows(ctx context.Context) (name string, rows []row.Row, err error) {
	if !a.HasCommittedRender(ctx) {
		return "", nil, nil
	}
	top := a.ownLinkedTop(ctx)
	if top == "" {
		return "", nil, nil
	}
	eng, err := a.Engine(ctx)
	if err != nil {
		return "", nil, err
	}
	name = a.linkedFolderTarget(ctx, top)
	if name == "" {
		return "", nil, nil
	}
	to, open := a.linkedFolderSource(ctx, eng, name)
	if !open {
		return "", nil, nil
	}
	folder, err := eng.List(ctx, to, schema.TablePolicies)
	if err != nil {
		return "", nil, nil //nolint:nilerr // the folder cannot be read in this command: nothing to say
	}
	own, err := eng.List(ctx, store.SourceRepo, schema.TablePolicies)
	if err != nil {
		return "", nil, errs.Prefix("read this repo's policies", err)
	}
	// a policy's scope names the place that holds it, so a key is set in
	// the repo by any live row of it there (engine.OwnPolicy reads them so)
	set := map[string]bool{}
	for _, r := range own {
		if !r.Deleted {
			set[fieldText(r, policyKeyField)] = true
		}
	}
	for _, r := range folder {
		if !committedRenderPolicy(r) || set[fieldText(r, policyKeyField)] {
			continue
		}
		set[fieldText(r, policyKeyField)] = true // one line per key
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(x, y row.Row) int {
		return strings.Compare(fieldText(x, policyKeyField), fieldText(y, policyKeyField))
	})
	return name, rows, nil
}

// doctorFolderOnlyRender is the D-1178 check (see the file comment). It
// only warns, under --fix too: `lore fix` runs doctor's fixes on every
// machine, and copying a value only this machine's folder holds into the
// repo there would change the committed files on that machine alone
// (D-1175); the person runs the printed command and commits it.
func (a *App) doctorFolderOnlyRender(ctx context.Context, warn func(string)) {
	name, rows, err := a.folderOnlyRenderRows(ctx)
	if err != nil {
		warn("could not compare this repo's settings with its linked folder's: " + err.Error())
		return
	}
	if len(rows) == 0 {
		return
	}
	keys := make([]string, 0, len(rows))
	cmds := make([]string, 0, len(rows))
	for _, r := range rows {
		keys = append(keys, fieldText(r, policyKeyField))
		cmds = append(cmds, copyRenderSettingCommand(r))
	}
	warn(fmt.Sprintf(doctorFolderOnlyRenderWarning, strings.Join(keys, ", "), name, strings.Join(cmds, " && ")))
}

// copyRenderSettingCommand is the command that sets r's key and value in
// the repo: `lore render --add-target` for context.targets (it also saves
// the definitions of the profiles it names), else `lore policy set` with
// --to repo (a list value as the comma list policy set takes).
func copyRenderSettingCommand(r row.Row) string {
	v := r.Fields[policyValueField]
	if j, ok := v.(value.JSON); ok { // a policy value is stored as JSON (policy.EntryFromRow)
		if inferred, err := value.Infer(j.Raw()); err == nil {
			v = inferred
		}
	}
	text := ""
	if v != nil && v.Kind() == value.KindList {
		text = strings.Join(value.ItemStrings(v), ",")
	} else if v != nil {
		text = v.String()
	}
	key := fieldText(r, policyKeyField)
	if key == string(policy.KeyContextTargets) {
		return "lore render --add-target " + text
	}
	return "lore policy set --key " + key + " --value " + valueArg(text) + " --to repo --yes"
}

// valueArg is text as one shell word: as it is when it holds only plain
// characters (a number, a comma list of names), else single-quoted.
func valueArg(text string) string {
	if text != "" && strings.Trim(text, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.,-/=:") == "" {
		return text
	}
	return shellQuote(text)
}
