package osrename

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestWriteFileConcurrentWritersAndReaders (devco:D-1079, hunt H-342):
// writers replacing one state file at once all succeed (none renames
// another's temp file away, as a shared "<file>.tmp" did), a reader beside
// them always sees one whole version (never an empty or half-written
// file), the file keeps the mode asked for, and no temp file is left.
func TestWriteFileConcurrentWritersAndReaders(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "stamp")
	versions := make([][]byte, 4)
	for i := range versions {
		versions[i] = bytes.Repeat([]byte{byte('a' + i)}, 4096)
	}
	if err := WriteFile(p, versions[0], 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errc := make(chan error, len(versions)*100)
	for _, v := range versions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				if err := WriteFile(p, v, 0o600); err != nil {
					errc <- err
				}
			}
		}()
	}
	stop := make(chan struct{})
	readErr := make(chan string, 1)
	go func() {
		defer close(readErr)
		for {
			select {
			case <-stop:
				return
			default:
			}
			got, err := ReadFile(p)
			if err != nil {
				readErr <- err.Error()
				return
			}
			if !whole(got, versions) {
				readErr <- "a torn read of " + string(got[:min(len(got), 16)])
				return
			}
		}
	}()
	wg.Wait()
	close(stop)
	close(errc)
	for err := range errc {
		t.Fatalf("a concurrent writer failed: %v", err)
	}
	if msg, bad := <-readErr; bad {
		t.Fatalf("reader: %s", msg)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temp file %s left", e.Name())
		}
	}
	if fi, err := os.Stat(p); err != nil || (os.PathSeparator == '/' && fi.Mode().Perm() != 0o600) {
		t.Fatalf("stat %v %v, want mode 0600", fi, err)
	}
}

// TestWriteFileMissingFolderLeavesNothing: a write into a folder that
// does not exist fails and creates nothing.
func TestWriteFileMissingFolderLeavesNothing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "gone", "stamp")
	if err := WriteFile(p, []byte("x"), 0o600); err == nil {
		t.Fatal("a write into a missing folder succeeded")
	}
	if _, err := os.Stat(filepath.Dir(p)); !os.IsNotExist(err) {
		t.Fatalf("the folder was created: %v", err)
	}
}

// whole reports whether got is one of versions exactly.
func whole(got []byte, versions [][]byte) bool {
	for _, v := range versions {
		if bytes.Equal(got, v) {
			return true
		}
	}
	return false
}
