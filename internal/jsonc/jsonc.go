// Package jsonc implements the small subset of JSON-with-comments handling the
// project needs: stripping comments / trailing commas for decoding, and
// editing a single value in place while preserving every other byte
// (comments, formatting, untouched fields).
package jsonc

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Strip converts JSONC to plain JSON: line comments, block comments and
// trailing commas are removed; string contents are left untouched. Removed
// comment bytes are replaced with spaces/newlines so offsets in decoder errors
// still roughly match the source.
func Strip(src []byte) []byte {
	s := string(src)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		switch {
		case s[i] == '"':
			j := stringEnd(s, i)
			b.WriteString(s[i:j])
			i = j
		case strings.HasPrefix(s[i:], "//") || strings.HasPrefix(s[i:], "/*"):
			j := commentEnd(s, i)
			b.WriteString(blank(s[i:j]))
			i = j
		case s[i] == ',' && trailingComma(s, i+1):
			b.WriteByte(' ')
			i++
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return []byte(b.String())
}

// Unmarshal decodes JSONC into v.
func Unmarshal(src []byte, v any) error {
	return json.Unmarshal(Strip(src), v)
}

func blank(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		return ' '
	}, s)
}

// stringEnd returns the index just past the closing quote of the string
// starting at s[i] (which must be '"').
func stringEnd(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		if s[j] == '\\' {
			j++
			continue
		}
		if s[j] == '"' {
			return j + 1
		}
	}
	return len(s)
}

// commentEnd returns the index just past the comment starting at s[i].
func commentEnd(s string, i int) int {
	if strings.HasPrefix(s[i:], "//") {
		if k := strings.IndexByte(s[i:], '\n'); k >= 0 {
			return i + k
		}
		return len(s)
	}
	if k := strings.Index(s[i+2:], "*/"); k >= 0 {
		return i + 2 + k + 2
	}
	return len(s)
}

// skipSpace skips whitespace and comments starting at i.
func skipSpace(s string, i int) int {
	for i < len(s) {
		switch {
		case s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r':
			i++
		case strings.HasPrefix(s[i:], "//") || strings.HasPrefix(s[i:], "/*"):
			i = commentEnd(s, i)
		default:
			return i
		}
	}
	return i
}

func trailingComma(s string, i int) bool {
	j := skipSpace(s, i)
	return j < len(s) && (s[j] == '}' || s[j] == ']')
}

// node is a parsed JSONC value with its byte span in the source.
type node struct {
	start, end int
	kind       byte // '{', '[', or 'v' for scalars
	keys       []string
	vals       []*node
}

type parser struct {
	s string
	i int
}

var errSyntax = errors.New("jsonc: syntax error")

func (p *parser) parse() (*node, error) {
	p.i = skipSpace(p.s, p.i)
	if p.i >= len(p.s) {
		return nil, errSyntax
	}
	switch p.s[p.i] {
	case '{':
		return p.container('{', '}')
	case '[':
		return p.container('[', ']')
	default:
		return p.scalar()
	}
}

func (p *parser) container(open, closeCh byte) (*node, error) {
	n := &node{start: p.i, kind: open}
	p.i++
	for {
		p.i = skipSpace(p.s, p.i)
		if p.i >= len(p.s) {
			return nil, errSyntax
		}
		if p.s[p.i] == closeCh {
			p.i++
			n.end = p.i
			return n, nil
		}
		if err := p.member(n); err != nil {
			return nil, err
		}
		p.i = skipSpace(p.s, p.i)
		if p.i < len(p.s) && p.s[p.i] == ',' {
			p.i++
		}
	}
}

func (p *parser) member(n *node) error {
	if n.kind == '{' {
		if p.s[p.i] != '"' {
			return errSyntax
		}
		j := stringEnd(p.s, p.i)
		var key string
		if err := json.Unmarshal([]byte(p.s[p.i:j]), &key); err != nil {
			return err
		}
		p.i = skipSpace(p.s, j)
		if p.i >= len(p.s) || p.s[p.i] != ':' {
			return errSyntax
		}
		p.i++
		n.keys = append(n.keys, key)
	}
	v, err := p.parse()
	if err != nil {
		return err
	}
	n.vals = append(n.vals, v)
	return nil
}

func (p *parser) scalar() (*node, error) {
	start := p.i
	if p.s[p.i] == '"' {
		p.i = stringEnd(p.s, p.i)
		return &node{start: start, end: p.i, kind: 'v'}, nil
	}
	for p.i < len(p.s) && !strings.ContainsRune(",}] \t\r\n/", rune(p.s[p.i])) {
		p.i++
	}
	if p.i == start {
		return nil, errSyntax
	}
	return &node{start: start, end: p.i, kind: 'v'}, nil
}

func (n *node) child(seg any) (*node, bool) {
	switch k := seg.(type) {
	case string:
		for i, key := range n.keys {
			if key == k && n.kind == '{' {
				return n.vals[i], true
			}
		}
	case int:
		if n.kind == '[' && k >= 0 && k < len(n.vals) {
			return n.vals[k], true
		}
	}
	return nil, false
}

// Set replaces (or inserts) the value at path with the JSON encoding of value
// and returns the edited document. Path segments are object keys (string) or
// array indexes (int). Only the final segment may be missing, and only when
// its parent is an object; everything outside the edited span is preserved
// byte for byte.
func Set(src []byte, path []any, value any) ([]byte, error) {
	if len(path) == 0 {
		return nil, errors.New("jsonc: empty path")
	}
	enc, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	p := &parser{s: string(src)}
	root, err := p.parse()
	if err != nil {
		return nil, err
	}
	parent := root
	for _, seg := range path[:len(path)-1] {
		next, ok := parent.child(seg)
		if !ok {
			return nil, fmt.Errorf("jsonc: path segment %v not found", seg)
		}
		parent = next
	}
	last := path[len(path)-1]
	if target, ok := parent.child(last); ok {
		return splice(p.s, target.start, target.end, string(enc)), nil
	}
	key, isKey := last.(string)
	if !isKey || parent.kind != '{' {
		return nil, fmt.Errorf("jsonc: cannot insert %v", last)
	}
	return insertKey(p.s, parent, key, string(enc)), nil
}

func insertKey(s string, obj *node, key, enc string) []byte {
	qk, _ := json.Marshal(key)
	if len(obj.vals) == 0 {
		return splice(s, obj.start+1, obj.start+1, fmt.Sprintf(" %s: %s ", qk, enc))
	}
	lastVal := obj.vals[len(obj.vals)-1]
	indent := lineIndent(s, lastVal.start)
	text := fmt.Sprintf(",\n%s%s: %s", indent, qk, enc)
	return splice(s, lastVal.end, lastVal.end, text)
}

// lineIndent returns the leading whitespace of the line containing offset i.
func lineIndent(s string, i int) string {
	ls := strings.LastIndexByte(s[:i], '\n') + 1
	j := ls
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	return s[ls:j]
}

func splice(s string, a, b int, repl string) []byte {
	return []byte(s[:a] + repl + s[b:])
}
