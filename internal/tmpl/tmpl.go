// Package tmpl expands command templates: an executable plus an argument
// array whose elements may contain {placeholders}. No shell is involved.
//
// Rules for each template element:
//   - scalar placeholders ({model}) are substituted;
//   - an element whose placeholders all resolve to "" is dropped, so optional
//     flags are written as "--model={model}";
//   - an element containing a list placeholder ({extra_dir}) is repeated once
//     per list item and dropped when the list is empty.
package tmpl

import (
	"fmt"
	"regexp"
	"strings"
)

var rePlaceholder = regexp.MustCompile(`\{([a-z_]+)\}`)

// Vars holds the values for one expansion.
type Vars struct {
	Scalars map[string]string
	Lists   map[string][]string
}

// Expand applies the rules above to every element of tpl.
func Expand(tpl []string, v Vars) []string {
	var out []string
	for _, el := range tpl {
		out = append(out, expandElement(el, v)...)
	}
	return out
}

func expandElement(el string, v Vars) []string {
	names := Names(el)
	if len(names) == 0 {
		return []string{el}
	}
	for _, n := range names {
		if items, ok := v.Lists[n]; ok {
			var out []string
			for _, it := range items {
				out = append(out, expandElement(strings.ReplaceAll(el, "{"+n+"}", it), v)...)
			}
			return out
		}
	}
	allEmpty := true
	s := rePlaceholder.ReplaceAllStringFunc(el, func(m string) string {
		val := v.Scalars[m[1:len(m)-1]]
		if val != "" {
			allEmpty = false
		}
		return val
	})
	if allEmpty {
		return nil
	}
	return []string{s}
}

// Names returns the placeholder names used in s.
func Names(s string) []string {
	var out []string
	for _, m := range rePlaceholder.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// Check reports placeholders in tpl that are not in allowed.
func Check(label string, tpl []string, allowed ...string) error {
	ok := map[string]bool{}
	for _, a := range allowed {
		ok[a] = true
	}
	for _, el := range tpl {
		for _, n := range Names(el) {
			if !ok[n] {
				return fmt.Errorf("%s: unknown placeholder {%s} (allowed: %s)", label, n, strings.Join(allowed, ", "))
			}
		}
	}
	return nil
}

// Uses reports whether any element of tpl references placeholder name.
func Uses(tpl []string, name string) bool {
	for _, el := range tpl {
		for _, n := range Names(el) {
			if n == name {
				return true
			}
		}
	}
	return false
}
