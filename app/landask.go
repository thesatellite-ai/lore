package app

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/thesatellite-ai/lore/wire"
)

// landAsk is LiveConfig.LandAsk (devco:D-1046, devco:D-1096): where the
// default branch is shared (a client repo, or a remote at a network
// address), `lore sync` and `lore land` ask the person at the terminal
// before pushing rows straight onto it. With no terminal on stdin and
// stderr (an agent, a script, CI) nobody can answer: false, so the rows go
// to the pull request branch without a question.
func landAsk(_ context.Context, question string) bool {
	if !wire.StdinIsTerminal() || !term.IsTerminal(int(os.Stderr.Fd())) {
		return false
	}
	return askYes(os.Stderr, os.Stdin, question)
}

// askYes prints question on w and reads one answer line from r: "y" or
// "yes" (any case) is yes, anything else (EOF included) is no.
func askYes(w io.Writer, r io.Reader, question string) bool {
	_, _ = fmt.Fprint(w, question)
	ans, _ := bufio.NewReader(r).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "y", "yes":
		return true
	}
	return false
}
