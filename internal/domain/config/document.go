// Package config is the domain model for haproxy.cfg. A Document is edited line
// by line, so comments, ordering and directives it does not know are preserved.
package config

import (
	"errors"
	"fmt"
	"strings"
)

// MaxSize is the largest configuration accepted, in bytes.
const MaxSize = 1 << 20

// token is one word of a line, with quoting resolved.
type token struct {
	text       string
	start, end int // position in the raw line
}

// line is one raw line with its parsed words.
type line struct {
	raw     string
	tokens  []token
	comment int // offset of a trailing comment, or len(raw)
}

func (l line) word(i int) string {
	if i < len(l.tokens) {
		return l.tokens[i].text
	}
	return ""
}

// rest returns the raw text from word i on, without the trailing comment.
func (l line) rest(i int) string {
	if i >= len(l.tokens) {
		return ""
	}
	return strings.TrimSpace(l.raw[l.tokens[i].start:l.comment])
}

func (l line) indent() string {
	return l.raw[:len(l.raw)-len(strings.TrimLeft(l.raw, " \t"))]
}

// with returns the line with new directives but the same indent and comment.
func (l line) with(text string) line {
	out := l.indent() + text
	if l.comment < len(l.raw) {
		out += " " + l.raw[l.comment:]
	}
	return parseLine(out)
}

// parseLine splits a line like HAProxy does: backslash escapes, single and
// double quotes, and comments starting at any unquoted #.
func parseLine(raw string) line {
	l := line{raw: raw, comment: len(raw)}
	var word strings.Builder
	start, quote := -1, byte(0)
	flush := func(end int) {
		if start >= 0 {
			l.tokens = append(l.tokens, token{word.String(), start, end})
			word.Reset()
			start = -1
		}
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if quote == 0 {
			if c == '#' {
				flush(i)
				l.comment = i
				return l
			}
			if c == ' ' || c == '\t' || c == '\r' {
				flush(i)
				continue
			}
		}
		if start < 0 {
			start = i
		}
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case c == '\\' && quote != '\'' && i+1 < len(raw):
			i++
			word.WriteByte(raw[i])
		default:
			word.WriteByte(c)
		}
	}
	flush(len(raw))
	return l
}

var sectionKinds = map[string]bool{
	"global": true, "defaults": true, "frontend": true, "backend": true, "listen": true,
	"peers": true, "resolvers": true, "userlist": true, "mailers": true, "program": true,
	"http-errors": true, "ring": true, "log-forward": true, "log-profile": true, "cache": true,
	"fcgi-app": true, "crt-store": true, "traces": true, "acme": true,
}

// section is a range of lines: lines[start] is the header, end is exclusive and
// does not include trailing blank lines and comments.
type section struct {
	kind, name string
	start, end int
}

// Document is a parsed haproxy.cfg.
type Document struct {
	lines []line
}

// Parse reads a configuration. Only text that can't be a configuration at all
// is an error; checking directives is left to HAProxy.
func Parse(content string) (*Document, error) {
	if len(content) > MaxSize {
		return nil, errors.New("configuration is too large")
	}
	for _, r := range content {
		if (r < ' ' && r != '\n' && r != '\t' && r != '\r') || r == 0x7f {
			return nil, fmt.Errorf("configuration contains the control character %U", r)
		}
	}
	d := &Document{}
	for _, raw := range strings.Split(content, "\n") {
		d.lines = append(d.lines, parseLine(raw))
	}
	return d, nil
}

func (d *Document) String() string {
	raw := make([]string, len(d.lines))
	for i, l := range d.lines {
		raw[i] = l.raw
	}
	return strings.Join(raw, "\n")
}

func (d *Document) sections() []section {
	var out []section
	for i, l := range d.lines {
		if len(l.tokens) == 0 {
			continue
		}
		if sectionKinds[l.word(0)] {
			out = append(out, section{kind: l.word(0), name: l.word(1), start: i})
		}
		if len(out) > 0 {
			out[len(out)-1].end = i + 1
		}
	}
	return out
}

func (d *Document) find(name string, kinds ...string) (section, bool) {
	for _, s := range d.sections() {
		for _, k := range kinds {
			if s.kind == k && s.name == name {
				return s, true
			}
		}
	}
	return section{}, false
}

// directive returns the line number of the first line in s starting with key.
func (d *Document) directive(s section, key string) (int, bool) {
	for i := s.start + 1; i < s.end; i++ {
		if d.lines[i].word(0) == key {
			return i, true
		}
	}
	return 0, false
}

// setDirective replaces, adds (directly below the header) or, for an empty
// value, removes a single-line directive.
func (d *Document) setDirective(s section, key, value string) {
	i, found := d.directive(s, key)
	switch {
	case found && value == "":
		d.remove(i, i+1)
	case found && d.lines[i].rest(1) != value:
		d.lines[i] = d.lines[i].with(key + " " + value)
	case !found && value != "":
		d.insert(s.start+1, d.indentOf(s)+key+" "+value)
	}
}

func (d *Document) indentOf(s section) string {
	for i := s.start + 1; i < s.end; i++ {
		if len(d.lines[i].tokens) > 0 {
			return d.lines[i].indent()
		}
	}
	return "    "
}

func (d *Document) insert(at int, raw ...string) {
	added := make([]line, len(raw))
	for i, r := range raw {
		added[i] = parseLine(r)
	}
	d.lines = append(d.lines[:at:at], append(added, d.lines[at:]...)...)
}

func (d *Document) remove(from, to int) {
	d.lines = append(d.lines[:from:from], d.lines[to:]...)
}
