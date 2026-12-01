package gitlock

import "strings"

// gitProcess is a git process running in a repository (gitsAlive): its pid
// and the plain words of its command ("git commit"), never its arguments.
type gitProcess struct {
	pid     int
	command string
}

// readOnlyGit are git subcommands that never take a repository's index or
// ref locks: a running one is no holder of a left lock (a read server
// keeps a `git cat-file --batch` open in a clone for hours).
var readOnlyGit = map[string]bool{
	"cat-file": true, "rev-parse": true, "rev-list": true, "log": true, "show": true,
	"ls-tree": true, "ls-files": true, "ls-remote": true, "for-each-ref": true, "show-ref": true,
	"diff-tree": true, "merge-base": true, "name-rev": true, "check-ignore": true, "check-attr": true,
	"version": true, "var": true, "upload-pack": true, "remote-http": true, "remote-https": true,
}

// subcommand is the first argument of a git command line that is not one
// of git's own options ("" when none): `-c x=y` and `-C dir` take a value.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-C" || args[i] == "-c":
			i++
		case !strings.HasPrefix(args[i], "-"):
			return args[i]
		}
	}
	return ""
}
