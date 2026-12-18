package formatgate

import (
	"strings"
	"testing"
)

// releasesAscending are release versions in their true order, across the
// first three-digit patch (devco:D-1143: v0.1.99's tag exists, so the next
// release is v0.1.100). A text compare puts "0.1.100" below "0.1.99" and
// "0.1.10" below "0.1.9"; every compare here must go by number.
var releasesAscending = []string{"0.1.9", "0.1.10", "0.1.98", "0.1.99", "0.1.100", "0.1.101", "0.1.999", "0.2.0", "1.0.0"}

// farAscending is the same patch step far above every feature this tree
// knows and above SourceRelease, so Check and MayWrite compare the stamp
// itself (effective raises a stamp to the newest feature it knows): no
// case here turns false when a later release raises SourceRelease.
var farAscending = []string{"50.0.9", "50.0.10", "50.0.99", "50.0.100", "50.0.101", "50.1.0"}

func TestVersionOrderThreeDigitPatch(t *testing.T) {
	for i, lo := range releasesAscending {
		if !ValidVersion(lo) || !ValidVersion("v"+lo) {
			t.Errorf("ValidVersion(%q) = false", lo)
		}
		for j, hi := range releasesAscending {
			want := i < j
			for _, pair := range [][2]string{{lo, hi}, {"v" + lo, hi}, {lo, "v" + hi}, {"v" + lo + "-rc.1", hi}} {
				if got := VersionBelow(pair[0], pair[1]); got != want {
					t.Errorf("VersionBelow(%q, %q) = %v, want %v", pair[0], pair[1], got, want)
				}
			}
			top := releasesAscending[max(i, j)]
			if got := MaxVersion(lo, hi); got != top {
				t.Errorf("MaxVersion(%q, %q) = %q, want %q", lo, hi, got, top)
			}
		}
	}
}

func TestFloorThreeDigitPatch(t *testing.T) {
	for i, bin := range farAscending {
		for j, floor := range farAscending {
			want := i >= j
			if got := MayWrite(bin, floor); got != want {
				t.Errorf("MayWrite(%q, %q) = %v, want %v", bin, floor, got, want)
			}
			if got := Check(bin, Declared{MinLoreVersion: floor}).Writable; got != want {
				t.Errorf("Check(%q, floor %q).Writable = %v, want %v", bin, floor, got, want)
			}
			if !want && !strings.Contains(Check(bin, Declared{MinLoreVersion: floor}).Err().Error(), "needs lore "+floor+" or later") {
				t.Errorf("Check(%q, floor %q): %v", bin, floor, Check(bin, Declared{MinLoreVersion: floor}).Err())
			}
		}
	}
}

// TestSourceBuildOfThreeDigitRelease: a source build of the tree that
// releases 0.1.100 counts as 0.1.100 (devco:D-1143), never as below 0.1.99.
func TestSourceBuildOfThreeDigitRelease(t *testing.T) {
	for _, bin := range []string{"dev", "", "0.1.0-dev", "v0.1.99-3-gabc1234", "v0.1.99-3-gabc1234-dirty", "abc1234"} {
		got := effectiveAt(bin, "0.1.100")
		for _, floor := range []string{"0.1.9", "0.1.10", "0.1.99", "0.1.100"} {
			if versionBelow(got, floor) {
				t.Errorf("source build %q of 0.1.100 counts as %s, below the floor %s", bin, got, floor)
			}
		}
		// far above every known feature, the source release is the whole answer
		if far := effectiveAt(bin, "50.0.100"); far != "50.0.100" {
			t.Errorf("source build %q of 50.0.100 counts as %s", bin, far)
		}
		if !versionBelow(effectiveAt(bin, "50.0.100"), "50.0.101") || versionBelow(effectiveAt(bin, "50.0.100"), "50.0.99") {
			t.Errorf("source build %q of 50.0.100 is not between 50.0.99 and 50.0.101", bin)
		}
	}
}

func TestCIPinsBelowThreeDigitPatch(t *testing.T) {
	text := strings.Join([]string{
		"run: curl -fsSL https://github.com/thesatellite-ai/lore/releases/download/v0.1.99/lore_linux_amd64.tar.gz",
		"run: curl -fsSL https://github.com/thesatellite-ai/lore/releases/download/v0.1.100/lore_linux_amd64.tar.gz",
		"run: lore upgrade --version v0.1.101",
		"LORE_VERSION_PIN: 0.1.10",
	}, "\n")
	pins := CIPins(text)
	if len(pins) != 4 {
		t.Fatalf("CIPins: %+v", pins)
	}
	var got []string
	for _, p := range CIPinsBelow(pins, "0.1.100") {
		got = append(got, p.Version)
	}
	if strings.Join(got, " ") != "v0.1.99 0.1.10" {
		t.Fatalf("pins below 0.1.100: %v, want v0.1.99 and 0.1.10", got)
	}
}
