package config

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/wjyfelen/claude-chatops-bot/internal/jsonc"
)

// ErrEmpty is returned for a settings file that is blank or only "{}".
var ErrEmpty = errors.New("the settings file has no settings")

// rePlaceholder matches a value still holding a template placeholder such as
// "<bot-member-id>".
var rePlaceholder = regexp.MustCompile(`^<.*>$`)

// precheck rejects an empty document and reports, by key path, every string
// value that is still a template placeholder.
func precheck(raw []byte) error {
	if len(bytes.TrimSpace(jsonc.Strip(raw))) == 0 {
		return ErrEmpty
	}
	var tree any
	if err := jsonc.Unmarshal(raw, &tree); err != nil {
		return err
	}
	if m, ok := tree.(map[string]any); ok && len(m) == 0 {
		return ErrEmpty
	}
	return errors.Join(placeholders("", tree)...)
}

func placeholders(at string, v any) []error {
	var errs []error
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			errs = append(errs, placeholders(strings.TrimPrefix(at+"."+k, "."), t[k])...)
		}
	case []any:
		for i, x := range t {
			errs = append(errs, placeholders(fmt.Sprintf("%s[%d]", at, i), x)...)
		}
	case string:
		if rePlaceholder.MatchString(strings.TrimSpace(t)) {
			errs = append(errs, fmt.Errorf("%s: %q is a template placeholder; fill in a real value", at, t))
		}
	}
	return errs
}
