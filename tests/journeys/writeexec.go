//go:build journeys && !windows

package journeys

import (
	"os"
	"syscall"
)

// jWriteExec writes a file the world will exec (a copied lore binary, a
// git hook, a fake program) with mode, holding syscall.ForkLock for reading
// while it is open for writing (as tests/fakeexec and setupe2e do): the
// journeys run in parallel, and a child forked while the file is open
// inherits the descriptor until its own exec, so an exec of the file in
// that window fails with ETXTBSY ("text file busy"; the shared-ssh
// journey's gate run hit it on jShapeUpgrade's copy of lore).
func jWriteExec(path string, data []byte, mode os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(path, data, mode)
}
