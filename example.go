// Package sagechatops exposes files at the repository root that the binary
// carries with it.
package sagechatops

import _ "embed"

// ExampleConfig is config.example.jsonc; `sage-chatops install` writes it as
// the starting settings file when none exists.
//
//go:embed config.example.jsonc
var ExampleConfig []byte
