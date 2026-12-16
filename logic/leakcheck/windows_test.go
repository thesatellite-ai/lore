package leakcheck

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"math/rand"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// refTextHits is the text rule as it was before devco:D-1105 (hunt
// H-369): every row's windows kept as strings in one map built per call.
// The property test checks the hashed, per-check index finds exactly the
// same text findings.
func refTextHits(it Item, rows []IndexRow, allowed map[string]bool, allows []TextAllow) []Finding {
	shingles := map[string][]string{}
	labels := map[string]string{}
	for _, r := range rows {
		if r.RepoKey || r.Table == tableActors || r.Table == tableTeams || r.Table == tableProjects {
			continue
		}
		labels[r.ID] = r.Label
		for _, t := range r.Texts {
			words := Words(t)
			for i := 0; i+MinRunWords <= len(words); i++ {
				if !contentWindow(words[i : i+MinRunWords]) {
					continue
				}
				k := strings.Join(words[i:i+MinRunWords], " ")
				if !containsID(shingles[k], r.ID) {
					shingles[k] = append(shingles[k], r.ID)
				}
			}
		}
	}
	if len(shingles) == 0 {
		return nil
	}
	words := contentWords(string(it.Content))
	window := func(i int) string {
		parts := make([]string, MinRunWords)
		for j := range parts {
			parts[j] = words[i+j].w
		}
		return strings.Join(parts, " ")
	}
	seen := map[string]bool{}
	var blocking, covered []Finding
	for i := 0; i+MinRunWords <= len(words); i++ {
		for _, row := range shingles[window(i)] {
			if allowed[row] || (i > 0 && containsID(shingles[window(i-1)], row)) {
				continue
			}
			n := MinRunWords
			for i+n < len(words) && containsID(shingles[window(i+n-MinRunWords+1)], row) {
				n++
			}
			run := make([]string, n)
			for j := range run {
				run[j] = words[i+j].w
			}
			h := PassageHash(run)
			f := Finding{Rule: RuleText, Where: it.Where, Line: words[i].line, RowID: row, Label: labels[row], Words: n,
				Detail: TextDetail(row, n), Hash: h, Passage: strings.Join(run, " ")}
			if a, ok := coveringAllow(allows, row, run, h, it.Path); ok {
				f.Warn, f.Allowed, f.Detail = true, a, AllowedDetail(row, n, a)
				covered = append(covered, f)
				continue
			}
			if k := row + "\x00" + strconv.FormatUint(uint64(h), 10); !seen[k] {
				seen[k] = true
				blocking = append(blocking, f)
			}
		}
	}
	return append(blocking, covered...)
}

// textOnly is the text findings of fs.
func textOnly(fs []Finding) []Finding {
	var out []Finding
	for _, f := range fs {
		if f.Rule == RuleText {
			out = append(out, f)
		}
	}
	return out
}

// TestHashedWindowsFindWhatTheOldIndexFound is the property test of
// devco:D-1105: over random stores (rows sharing words and passages, a
// row id twice, a code-like row) and random checked text (passages copied
// across lines, cut short at 7 words, mixed with noise), the hashed index
// built only for the checked items finds exactly the text findings the
// old string index found; and rows kept with their windows (PrepareWindows,
// through gob as the on-disk cache keeps them) find the same as rows that
// were not.
func TestHashedWindowsFindWhatTheOldIndexFound(t *testing.T) {
	t.Parallel()
	vocab := strings.Fields("billing retry queue worker deploy staging invoice nightly customer export schema cache token webhook refund region backup alert latency rollout")
	rng := rand.New(rand.NewSource(1105))
	sentence := func(n int) string {
		w := make([]string, n)
		for i := range w {
			w[i] = vocab[rng.Intn(len(vocab))]
		}
		return strings.Join(w, " ")
	}
	for round := range 200 {
		var rows []IndexRow
		for i := range 2 + rng.Intn(12) {
			id := fmt.Sprintf("mem_%032x", round*100+i)
			if i > 0 && rng.Intn(8) == 0 {
				id = rows[rng.Intn(len(rows))].ID // the same id in two stores
			}
			texts := []string{sentence(rng.Intn(40))}
			if rng.Intn(3) == 0 {
				texts = append(texts, sentence(rng.Intn(20)))
			}
			if rng.Intn(10) == 0 {
				texts = append(texts, `if (x) { return a.b(c); } // `+sentence(4))
			}
			rows = append(rows, IndexRow{ID: id, Table: "memories", Label: "[acme/f" + strconv.Itoa(i) + "]", Texts: texts})
		}
		rows = append(rows, IndexRow{ID: fmt.Sprintf("act_%032x", round), Table: tableActors, Label: "[acme/org]", Texts: []string{sentence(12)}})
		var b strings.Builder
		for range 1 + rng.Intn(5) {
			r := rows[rng.Intn(len(rows))]
			t0 := Words(strings.Join(r.Texts, " "))
			if len(t0) > 0 {
				from := rng.Intn(len(t0))
				to := min(len(t0), from+MinRunWords-1+rng.Intn(10))
				part := t0[from:to]
				if rng.Intn(2) == 0 && len(part) > 3 {
					part = append(append(append([]string{}, part[:3]...), "\n"), part[3:]...) // a passage across lines
				}
				b.WriteString(strings.Join(part, " "))
			}
			b.WriteString(" " + sentence(rng.Intn(6)) + "\n")
		}
		it := Item{Where: "commit message", Content: []byte(b.String())}
		allowed := map[string]bool{}
		if rng.Intn(4) == 0 {
			allowed[rows[0].ID] = true
		}
		want := refTextHits(it, rows, allowed, nil)
		got := textHits(it, string(it.Content), NewIndex(rows, nil).forItems([]Item{it}), allowed, nil)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("round %d: hashed index found\n%v\nthe old index found\n%v\ninput %q", round, got, want, it.Content)
		}

		kept := append([]IndexRow(nil), rows...)
		PrepareWindows(kept)
		var buf bytes.Buffer
		if err := gob.NewEncoder(&buf).Encode(kept); err != nil {
			t.Fatal(err)
		}
		var back []IndexRow
		if err := gob.NewDecoder(&buf).Decode(&back); err != nil {
			t.Fatal(err)
		}
		plain, cached := Check([]Item{it}, NewIndex(rows, nil), Options{}), Check([]Item{it}, NewIndex(back, nil), Options{})
		if !reflect.DeepEqual(cached, plain) {
			t.Fatalf("round %d: rows kept with their windows found\n%v\nrows without found\n%v", round, cached, plain)
		}
		sorted := append([]Finding(nil), want...)
		sortFindings(sorted)
		if !reflect.DeepEqual(textOnly(plain), sorted) && len(allowed) == 0 {
			t.Fatalf("round %d: Check's text findings\n%v\nthe old index found\n%v", round, textOnly(plain), sorted)
		}
	}
}

// TestCheckBuildsOnlyTheCheckedWindows pins the cost side of D-1105: the
// index Check matches against holds only the windows the checked items
// hold, never every window of every row.
func TestCheckBuildsOnlyTheCheckedWindows(t *testing.T) {
	t.Parallel()
	var rows []IndexRow
	for i := range 2000 {
		rows = append(rows, IndexRow{ID: fmt.Sprintf("mem_%032x", i), Table: "memories", Label: "[acme/ops]",
			Texts: []string{fmt.Sprintf("the nightly billing worker %d retries every queue before the staging deploy of region %d", i, i)}})
	}
	idx := NewIndex(rows, nil)
	it := Item{Where: "commit message", Content: []byte("Fix the checkout page")}
	if v := idx.forItems([]Item{it}); len(v.shingles) != 0 {
		t.Fatalf("a message of four words built %d windows, want none", len(v.shingles))
	}
	leak := Item{Where: "commit message", Content: []byte("note: the nightly billing worker 7 retries every queue before the staging deploy")}
	fs := Check([]Item{leak}, idx, Options{})
	if len(fs) != 1 || fs[0].RowID != rows[7].ID {
		t.Fatalf("Check = %v, want the text of %s", fs, rows[7].ID)
	}
	if idx.shingles != nil {
		t.Fatal("Check changed the shared index; it must build a view per call")
	}
}
