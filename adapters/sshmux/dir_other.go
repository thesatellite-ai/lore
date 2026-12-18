//go:build !unix

package sshmux

import "github.com/thesatellite-ai/lore/model/errs"

// ownDir is never reached off unix (Prepare stops on Windows first).
func ownDir(dir string) error {
	return errs.New(errs.Unsupported, "sshmux: no shared ssh connection on this system: "+dir)
}
