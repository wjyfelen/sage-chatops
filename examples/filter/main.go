// Command filter is an example outbound filter for claude-chatops-bot.
//
// Contract: a JSON object {"content", "chat", "sender", "question"} arrives on
// stdin; one JSON decision goes to stdout:
//
//	{"action": "allow"}
//	{"action": "replace", "text": "<new content>"}
//	{"action": "block"}
//
// This example only masks a placeholder word and ships no real rules. Build it
// with `go build -o <dir>/chatops-filter ./examples/filter` and set
// "outbound": {"argv": ["<dir>/chatops-filter"]}.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// word is the placeholder this example masks.
const word = "EXAMPLE_WORD"

type input struct {
	Content  string `json:"content"`
	Chat     string `json:"chat"`
	Sender   string `json:"sender"`
	Question string `json:"question"`
}

type decision struct {
	Action string `json:"action"`
	Text   string `json:"text,omitempty"`
}

func decide(in input) decision {
	if strings.Contains(in.Content, word) {
		return decision{Action: "replace", Text: strings.ReplaceAll(in.Content, word, "***")}
	}
	return decision{Action: "allow"}
}

// run reads one request and writes one decision; a malformed request is an
// error, which the bot treats according to outbound.on_error.
func run(stdin io.Reader, stdout io.Writer) error {
	var in input
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(decide(in))
}

// exit is replaced in tests.
var exit = os.Exit

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "filter:", err)
		exit(1)
	}
}
