package config

import (
	"regexp"
	"strings"
)

// match is a recognised test for host names or paths: an inline "{ … }" or one
// line of a named acl. Its values are shown to people with a * as wildcard.
type match struct {
	line   int
	acl    string // name of the acl, or empty if inline
	fetch  string // what is compared, such as hdr(host)
	wild   bool   // values are suffixes (hosts) or prefixes (paths)
	values []token
}

// notation returns a value the way people write it, if that is possible.
type notation func(value string, wild bool) (string, bool)

func hostNotation(value string, wild bool) (string, bool) {
	if wild {
		return "*" + value, !strings.Contains(value, "*")
	}
	return value, true
}

func pathNotation(value string, wild bool) (string, bool) {
	ok := strings.HasPrefix(value, "/") && !strings.Contains(value, "*")
	if wild {
		value += "*"
	}
	return value, ok
}

var (
	hostFetch = regexp.MustCompile(`^(?i:(req\.)?hdr(_end)?\(host\)|req\.ssl_sni|ssl_fc_sni)(,(lower|host_only|field\(1,:\)))*$`)
	pathFetch = regexp.MustCompile(`^path(_beg)?$`)
)

// parseMatch reads "<fetch> <flags> <values>".
func parseMatch(words []token, fetch *regexp.Regexp, wildMethod string, show notation) (match, bool) {
	if len(words) < 2 || !fetch.MatchString(words[0].text) {
		return match{}, false
	}
	m := match{fetch: words[0].text}
	if special := "_" + wildMethod; strings.Contains(m.fetch, special) {
		m.fetch, m.wild = strings.Replace(m.fetch, special, "", 1), true
	}
	n := 1
	for ; n < len(words) && strings.HasPrefix(words[n].text, "-"); n++ {
		if words[n].text == "-i" {
			continue
		}
		if words[n].text == "--" { // the values may start with a dash
			n++
			break
		}
		if words[n].text != "-m" || n+1 == len(words) {
			return match{}, false
		}
		n++
		switch words[n].text {
		case wildMethod:
			m.wild = true
		case "str":
			m.wild = false
		default:
			return match{}, false
		}
	}
	m.values = words[n:]
	for _, v := range m.values {
		if _, ok := show(v.text, m.wild); !ok || v.text == "{" || v.text == "}" {
			return match{}, false
		}
	}
	return m, len(m.values) > 0
}

func (m match) shown(show notation) []string {
	var out []string
	for _, v := range m.values {
		s, _ := show(v.text, m.wild)
		out = append(out, s)
	}
	return out
}

// term is one operand of a condition: an acl name or an inline test.
type term []token

func (t term) inline() bool { return t[0].text == "{" }

// terms splits a condition into alternatives of terms that must all be true.
// Negation and quoting are not understood, so such conditions are refused.
func terms(l line, from int) (alternatives [][]term, ok bool) {
	if from >= len(l.tokens) || strings.ContainsAny(l.raw[:l.comment], `"'\`) {
		return nil, false
	}
	current := []term{}
	for i := from; i < len(l.tokens); i++ {
		switch w := l.tokens[i].text; {
		case w == "||" || w == "or":
			alternatives = append(alternatives, current)
			current = nil
		case strings.HasPrefix(w, "!"):
			return nil, false
		case w == "{":
			end := i + 1
			for end < len(l.tokens) && l.tokens[end].text != "}" {
				end++
			}
			if end == len(l.tokens) {
				return nil, false
			}
			current = append(current, l.tokens[i:end+1])
			i = end
		default:
			current = append(current, l.tokens[i:i+1])
		}
	}
	alternatives = append(alternatives, current)
	for _, a := range alternatives {
		if len(a) == 0 {
			return nil, false
		}
	}
	return alternatives, true
}

// resolve finds the tests behind a term, or fails if any is not recognised.
func (d *Document) resolve(s section, at int, t term, fetch *regexp.Regexp, wildMethod string, show notation) ([]match, bool) {
	if t.inline() {
		m, ok := parseMatch(t[1:len(t)-1], fetch, wildMethod, show)
		m.line = at
		return []match{m}, ok
	}
	var out []match
	for i := s.start + 1; i < s.end; i++ {
		l := d.lines[i]
		if l.word(0) != "acl" || l.word(1) != t[0].text {
			continue
		}
		if strings.ContainsAny(l.raw[:l.comment], `"'\`) {
			return nil, false
		}
		m, ok := parseMatch(l.tokens[2:], fetch, wildMethod, show)
		if !ok {
			return nil, false
		}
		m.line, m.acl = i, t[0].text
		out = append(out, m)
	}
	return out, len(out) > 0
}

func (d *Document) hostTerm(s section, at int, t term) ([]match, bool) {
	return d.resolve(s, at, t, hostFetch, "end", hostNotation)
}

func (d *Document) pathTerm(s section, at int, t term) ([]match, bool) {
	return d.resolve(s, at, t, pathFetch, "beg", pathNotation)
}

// aclNames lists the named acls a line refers to in a condition.
func aclNames(l line, from int) []string {
	var out []string
	if alternatives, ok := terms(l, from); ok {
		for _, a := range alternatives {
			for _, t := range a {
				if !t.inline() {
					out = append(out, t[0].text)
				}
			}
		}
	}
	return out
}

// dropUnusedACL removes an acl if no other line in its section mentions it.
func (d *Document) dropUnusedACL(sectionKind, sectionName, acl string) {
	s, ok := d.find(sectionName, sectionKind)
	if !ok {
		return
	}
	mention := regexp.MustCompile(`(^|[^A-Za-z0-9_.:-])` + regexp.QuoteMeta(acl) + `($|[^A-Za-z0-9_.:-])`)
	for i := s.start + 1; i < s.end; i++ {
		l := d.lines[i]
		if !(l.word(0) == "acl" && l.word(1) == acl) && mention.MatchString(l.raw[:l.comment]) {
			return
		}
	}
	for i := s.end - 1; i > s.start; i-- {
		if d.lines[i].word(0) == "acl" && d.lines[i].word(1) == acl {
			d.remove(i, i+1)
		}
	}
}
