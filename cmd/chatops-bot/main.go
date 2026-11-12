// Command chatops-bot answers @-mentions in team chats with a local
// Claude Code (`claude --print`) running in a configured working directory.
// Installed as the lark-cli shim, the same binary queues lark-cli calls
// behind the daemon's lock.
package main

import (
	"os"

	"github.com/wjyfelen/claude-chatops-bot/internal/app"
)

// exit is replaced in tests.
var exit = os.Exit

func main() {
	exit(app.Start(os.Args[0], os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
