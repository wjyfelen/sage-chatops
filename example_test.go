package sagechatops

import (
	"bytes"
	"testing"
)

func TestExampleConfigEmbedded(t *testing.T) {
	if !bytes.Contains(ExampleConfig, []byte(`"bots"`)) {
		t.Fatal("config.example.jsonc is not embedded")
	}
}
