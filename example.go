// Package chatopsbot exposes files at the repository root that the binary
// carries with it.
package chatopsbot

import _ "embed"

// ExampleConfig is config.example.jsonc; `chatops-bot install` writes it as
// the starting settings file when none exists.
//
//go:embed config.example.jsonc
var ExampleConfig []byte
