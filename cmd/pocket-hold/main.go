// pocket-hold keeps a coding CLI running across dropped connections and
// Pocket AI restarts (internal/hold), and runs the machine side of the link
// (internal/relay). It also reads and cuts a session file there for a rewind
// (internal/sessionfile). Pocket AI installs it on each machine.
package main

import (
	"os"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/hold"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/relay"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/sessionfile"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "relay" || os.Args[1] == "fence" || os.Args[1] == "probe") {
		os.Exit(relay.Main(os.Args[1:]))
	}
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], "claude-") {
		os.Exit(sessionfile.Main(os.Args[1:]))
	}
	os.Exit(hold.Main(os.Args[1:]))
}
