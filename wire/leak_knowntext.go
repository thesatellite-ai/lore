package wire

// leak_knowntext.go — a passage the remote already has is not new (public
// issue #267, devco:D-1078). The text rule (F16) refused a commit of
// generated code because an internal note quotes a library's standard
// error message, though the client repo already held that message in
// other generated files on its remote: committing it again shares nothing
// the client does not have. #128 (prepush_known.go) only forgave a line
// at the same path, and a text allow is narrowed to one file, so every
// new generated file needed its own allow, or --no-verify, which turns
// the secret check and the leak guard off for the whole commit.
//
//	F16 would refuse ─▶ the text findings' passages (Finding.Passage)
//	   ─▶ the commits the remote has (WithKnownText: the commit check's
//	   history bases and remote default/upstream tips, or the push's
//	   bases) ─▶ per passage, `git grep -l --all-match` of a few of its
//	   words for candidate files ─▶ `cat-file --batch` of them
//	─▶ a finding whose whole run of words is in one of those files is
//	   let through, named as "already in <file> at <commit>", when no
//	   text allow lets the passage into that file (D-906); the finding's
//	   own file counts only for the line itself (#268, WithReplacedLines):
//	   the passage was in the text the diff replaced at that line, so a
//	   changed line keeps it, while a new line or a line that gains it
//	   repeating the file's old text is refused (D-720, D-728)
//	─▶ every other finding still refuses.
//
// Only the text rule: a metadata value marked internal or sensitive stays
// refused wherever else it appears (an allow names it on purpose). Only
// commits the remote has: a passage in an unpushed commit is new to the
// remote, and the push check reads it again. Any git error leaves the
// finding standing (fails closed). Nothing runs on a clean check.

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/logic/leakcheck"
)

// Limits of what a refused check reads from the remote's commits.
const (
	maxKnownTextCommits = 8        // commits whose trees are searched
	maxKnownTextFiles   = 200      // candidate files read per check
	maxKnownTextBlob    = 8 << 20  // a bigger file is not read (its passages stay new)
	maxKnownTextTotal   = 64 << 20 // all candidate files read together
	knownTextTerms      = 4        // words of a passage git grep narrows candidates by
)

// knownTextKey carries where the F16 check looks for passages the remote
// already has (WithKnownText).
type knownTextKey struct{}

// knownTextSource is the repo and its commits the remote has; commits is
// called only when a text finding would refuse, so a clean check starts no
// extra git process (the hook's git budget, D-780).
type knownTextSource struct {
	dir     string
	commits func() []string
}

// WithKnownText returns ctx whose F16 check lets a text finding through
// when its whole passage is already in a file of one of commits (commits
// the remote has, in the repository at dir), in any path: the commit and
// push hooks set it (#267). Without it every finding refuses, as before.
func WithKnownText(ctx context.Context, dir string, commits func() []string) context.Context {
	if dir == "" || commits == nil {
		return ctx
	}
	return context.WithValue(ctx, knownTextKey{}, knownTextSource{dir: dir, commits: commits})
}

// commitKnownCommits are the commits a commit check counts as already on
// the remote: the history bases (historyBases) and the remote-tracking
// tips of the upstream and each remote's default branch. historyBases
// answers HEAD also when no remote holds it (no remote, or a history the
// remote does not share); HEAD counts here only when a remote has it.
func commitKnownCommits(ctx context.Context, top string) []string {
	var out []string
	for _, c := range historyBases(ctx, top) {
		if c != "HEAD" || headPushed(ctx, top) {
			out = append(out, c)
		}
	}
	return slices.Compact(append(out, remoteBranchTips(ctx, top)...))
}

// headPushed reports whether a remote-tracking ref holds HEAD (false on
// any git error, or when there is no remote-tracking ref).
func headPushed(ctx context.Context, top string) bool {
	refs, err := gitRun{dir: top, args: []string{"for-each-ref", "--count=1", "--format=%(refname)", "refs/remotes/"}}.output(ctx)
	if err != nil || strings.TrimSpace(string(refs)) == "" {
		return false
	}
	out, err := gitRun{dir: top, args: []string{"rev-list", "-1", "HEAD", "--not", "--remotes"}}.output(ctx)
	return err == nil && strings.TrimSpace(string(out)) == ""
}

// splitKnownPassages returns fs without the text findings whose passage the
// remote already has (see the file comment), and those findings marked
// Warn with a detail naming the file and commit that hold the passage.
// allows are the check's text allows: a file only an allow let the
// passage into (D-906: the allow covers that file only) is not a place
// the repo holds it on its own. The finding's own file is such a place
// only when the passage was on the finding's line before the change
// (#268, devco:D-1080, onItsOldLine): the commit check reads a changed
// line whole (D-720), so editing other words of a line that already held
// the passage on the remote used to refuse the unchanged passage, while a
// new line repeating the file's text is still refused (D-720, D-728).
func splitKnownPassages(ctx context.Context, fs []leakcheck.Finding, allows []leakcheck.TextAllow) (block, known []leakcheck.Finding) {
	src, ok := ctx.Value(knownTextKey{}).(knownTextSource)
	if !ok {
		return fs, nil
	}
	var passages []string
	for _, f := range fs {
		if f.Rule == leakcheck.RuleText && f.Passage != "" && !slices.Contains(passages, f.Passage) {
			passages = append(passages, f.Passage)
		}
	}
	if len(passages) == 0 {
		return fs, nil
	}
	have := knownPassages(ctx, src.dir, src.commits(), passages)
	if len(have) == 0 {
		return fs, nil
	}
	for _, f := range fs {
		var at knownPlace
		ok := false
		if f.Rule == leakcheck.RuleText {
			at, ok = independentPlace(have[f.Passage], f, allows, onItsOldLine(ctx, f))
		}
		if !ok {
			block = append(block, f)
			continue
		}
		f.Warn = true
		f.Detail = knownPassageDetail(f.RowID, f.Words, at)
		known = append(known, f)
	}
	return block, known
}

// independentPlace is the first of places that holds f's passage on its
// own: a file no text allow lets the passage into, and not f's own file
// unless oldLine (the passage was on f's line before the change, #268).
func independentPlace(places []knownPlace, f leakcheck.Finding, allows []leakcheck.TextAllow, oldLine bool) (knownPlace, bool) {
	run := strings.Fields(f.Passage)
	for _, at := range places {
		if (at.path != f.Path || oldLine) && !leakcheck.AllowCoversRun(allows, run, at.path) {
			return at, true
		}
	}
	return knownPlace{}, false
}

// onItsOldLine reports whether f's passage was on f's line before the
// change: every text the diffs replaced at that line (WithReplacedLines)
// holds the whole passage. False with no such text, for a line a hunk
// only adds, and for a passage that runs past the replaced lines.
func onItsOldLine(ctx context.Context, f leakcheck.Finding) bool {
	olds := replacedLinesOf(ctx)[f.Path][f.Line]
	if len(olds) == 0 || f.Passage == "" {
		return false
	}
	for _, old := range olds {
		words := " " + strings.Join(leakcheck.Words(old), " ") + " "
		if !strings.Contains(words, " "+f.Passage+" ") {
			return false
		}
	}
	return true
}

// knownPlace is a file version that holds a passage: the commit and path.
type knownPlace struct {
	commit string
	path   string
}

// knownPassageDetail is the line of a text finding let through because the
// remote already has its passage.
func knownPassageDetail(rowID string, words int, at knownPlace) string {
	c := at.commit
	if len(c) > 12 {
		c = c[:12]
	}
	return "matches internal note " + rowID + " (" + strconv.Itoa(words) + " words in a row), already in " + at.path + " at " + c + " on the remote, so it shares nothing new"
}

// knownPassages is, per passage of passages found in a file of one of
// commits, every place that holds it. Empty on any git error.
func knownPassages(ctx context.Context, dir string, commits, passages []string) map[string][]knownPlace {
	out := map[string][]knownPlace{}
	var tips []string
	for _, c := range commits {
		if len(tips) >= maxKnownTextCommits {
			break
		}
		o, err := gitRun{dir: dir, args: []string{"rev-parse", "-q", "--verify", c + "^{commit}"}}.output(ctx)
		if t := strings.TrimSpace(string(o)); err == nil && t != "" && !slices.Contains(tips, t) {
			tips = append(tips, t)
		}
	}
	if len(tips) == 0 {
		return out
	}
	want := map[knownPlace][]string{} // candidate file → the passages it may hold
	var places []knownPlace
	for _, p := range passages {
		for _, at := range grepCandidates(ctx, dir, tips, p) {
			if _, ok := want[at]; !ok {
				if len(places) >= maxKnownTextFiles {
					break
				}
				places = append(places, at)
			}
			want[at] = append(want[at], p)
		}
	}
	if len(places) == 0 {
		return out
	}
	contents := readPlaces(ctx, dir, places)
	for _, at := range places {
		b, ok := contents[at]
		if !ok {
			continue
		}
		words := " " + strings.Join(leakcheck.Words(string(b)), " ") + " "
		for _, p := range want[at] {
			if strings.Contains(words, " "+p+" ") {
				out[p] = append(out[p], at)
			}
		}
	}
	return out
}

// grepCandidates are the files of tips holding every one of a few words of
// passage (`git grep -l -i -F --all-match`), the longest plain ASCII ones:
// git grep's -i folds ASCII case only. A passage with no such word has no
// candidates (it stays refused).
func grepCandidates(ctx context.Context, dir string, tips []string, passage string) []knownPlace {
	terms := searchTerms(passage)
	if len(terms) == 0 {
		return nil
	}
	args := []string{"grep", "-z", "-l", "-I", "-i", "-F", "--all-match"}
	for _, t := range terms {
		args = append(args, "-e", t)
	}
	args = append(append(args, tips...), "--")
	o, err := gitRun{dir: dir, args: args}.output(ctx)
	if err != nil {
		return nil // exit 1 is "no match"; any other failure fails closed too
	}
	var out []knownPlace
	for _, l := range strings.Split(string(o), "\x00") {
		for _, t := range tips {
			if p, ok := strings.CutPrefix(l, t+":"); ok && p != "" && !strings.ContainsAny(p, "\n\r") {
				out = append(out, knownPlace{commit: t, path: p})
				break
			}
		}
	}
	return out
}

// searchTerms are up to knownTextTerms distinct words of passage made of
// ASCII letters and digits only, longest first.
func searchTerms(passage string) []string {
	var terms []string
	for _, w := range strings.Fields(passage) {
		if asciiWord(w) && !slices.Contains(terms, w) {
			terms = append(terms, w)
		}
	}
	sort.SliceStable(terms, func(i, j int) bool { return len(terms[i]) > len(terms[j]) })
	if len(terms) > knownTextTerms {
		terms = terms[:knownTextTerms]
	}
	return terms
}

// asciiWord reports whether w is only ASCII letters and digits.
func asciiWord(w string) bool {
	for i := 0; i < len(w); i++ {
		c := w[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return w != ""
}

// readPlaces reads the file versions places name: one `cat-file
// --batch-check` for their sizes, one `cat-file --batch` of the blobs that
// fit (each at most maxKnownTextBlob, all together at most
// maxKnownTextTotal). A missing, non-blob or too big version is left out.
func readPlaces(ctx context.Context, dir string, places []knownPlace) map[knownPlace][]byte {
	out := map[knownPlace][]byte{}
	var in strings.Builder
	for _, at := range places {
		in.WriteString(at.commit + ":" + at.path + "\n")
	}
	res, err := gitRun{dir: dir, args: []string{"cat-file", "--batch-check"}, stdin: []byte(in.String())}.output(ctx)
	if err != nil {
		return out
	}
	var read []knownPlace
	var oids []string
	total := 0
	for i, l := range strings.Split(strings.TrimRight(string(res), "\n"), "\n") {
		f := strings.Fields(l) // "<oid> blob <size>", or "<query> missing"
		if i >= len(places) || len(f) != 3 || f[1] != "blob" {
			continue
		}
		size, err := strconv.Atoi(f[2])
		if err != nil || size > maxKnownTextBlob || total+size > maxKnownTextTotal {
			continue
		}
		total += size
		read = append(read, places[i])
		oids = append(oids, f[0])
	}
	if len(oids) == 0 {
		return out
	}
	body, err := gitRun{dir: dir, args: []string{"cat-file", "--batch"}, stdin: []byte(strings.Join(oids, "\n") + "\n")}.output(ctx)
	if err != nil {
		return out
	}
	r := bufio.NewReader(bytes.NewReader(body))
	for _, at := range read {
		header, err := r.ReadString('\n')
		if err != nil {
			return out
		}
		f := strings.Fields(header) // "<oid> blob <size>"
		if len(f) != 3 {
			return out
		}
		size, err := strconv.Atoi(f[2])
		if err != nil {
			return out
		}
		content := make([]byte, size+1) // content and the trailing newline
		if _, err := io.ReadFull(r, content); err != nil {
			return out
		}
		out[at] = content[:size]
	}
	return out
}
