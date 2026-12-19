//go:build unix

package sshmux

import (
	"os"
	"syscall"

	"github.com/thesatellite-ai/lore/model/errs"
)

// ownDir makes dir (mode 0700) and checks it is a real folder of this
// account that nobody else can enter: the sockets in it reach a logged-in
// connection to the person's git host.
func ownDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errs.FileIO("make", dir, err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return errs.FileIO("read", dir, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok || int(st.Uid) != os.Getuid() || fi.Mode().Perm()&0o077 != 0 {
		return errs.New(errs.BadPath, "sshmux: "+dir+" is not a private folder of this account")
	}
	return nil
}
