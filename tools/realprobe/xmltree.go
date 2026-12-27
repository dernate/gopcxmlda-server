package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The parser below keeps the byte position of everything it reads. The
// redaction replaces single attribute values and texts and leaves every
// other byte of an answer as the server sent it, which an ordinary XML
// library, reading and writing the document anew, would not do.

type span struct{ start, end int }

type attr struct {
	prefix, local string
	value         string // unescaped
	name, val     span   // val is without the quotes
}

// isNamespace reports whether a is a namespace declaration, and for which
// prefix ("" for the default namespace).
func (a attr) isNamespace() (string, bool) {
	if a.prefix == "xmlns" {
		return a.local, true
	}
	return "", a.prefix == "" && a.local == "xmlns"
}

type node struct {
	prefix, local, ns string
	attrs             []attr
	kids              []*node
	parent            *node
	outer             span // the whole element
	inner             span // between start and end tag
	texts             []span
	text              string // all direct text, unescaped
	hasOpaque         bool   // holds a comment or processing instruction
	countOpaque       int
}

type document struct {
	root   *node
	opaque []span // comments, processing instructions, DOCTYPE
}

const maxDepth = 200

func parseXML(s string) (*document, error) {
	d := &document{}
	var cur *node
	depth := 0
	bad := func(pos int, what string) error { return fmt.Errorf("byte %d: %s", pos, what) }
	addText := func(sp span, text string) error {
		if cur == nil {
			if strings.TrimSpace(strings.TrimPrefix(text, "\ufeff")) != "" {
				return bad(sp.start, "text outside the root element")
			}
			return nil
		}
		cur.texts = append(cur.texts, sp)
		cur.text += text
		return nil
	}
	for i := 0; i < len(s); {
		if s[i] != '<' {
			j := strings.IndexByte(s[i:], '<')
			if j < 0 {
				j = len(s) - i
			}
			if err := addText(span{i, i + j}, unescape(s[i:i+j])); err != nil {
				return nil, err
			}
			i += j
			continue
		}
		rest := s[i:]
		until := func(end string) int {
			j := strings.Index(rest, end)
			if j < 0 {
				return -1
			}
			return i + j + len(end)
		}
		switch {
		case strings.HasPrefix(rest, "<![CDATA["):
			e := until("]]>")
			if e < 0 {
				return nil, bad(i, "CDATA section without end")
			}
			if err := addText(span{i, e}, s[i+9:e-3]); err != nil {
				return nil, err
			}
			i = e
		case strings.HasPrefix(rest, "<!--"), strings.HasPrefix(rest, "<?"), strings.HasPrefix(rest, "<!"):
			end := ">"
			if strings.HasPrefix(rest, "<!--") {
				end = "-->"
			} else if strings.HasPrefix(rest, "<?") {
				end = "?>"
			}
			e := until(end)
			if e < 0 {
				return nil, bad(i, "markup without end")
			}
			if !strings.HasPrefix(rest, "<?xml ") {
				d.opaque = append(d.opaque, span{i, e})
				if cur != nil {
					cur.hasOpaque = true
					cur.countOpaque++
				}
			}
			i = e
		case strings.HasPrefix(rest, "</"):
			e := until(">")
			if e < 0 {
				return nil, bad(i, "end tag without end")
			}
			p, l := splitName(strings.TrimSpace(s[i+2 : e-1]))
			if cur == nil || cur.prefix != p || cur.local != l {
				return nil, bad(i, "end tag that does not match")
			}
			cur.inner.end, cur.outer.end = i, e
			cur = cur.parent
			depth--
			i = e
		default:
			n, e, selfClosed, err := parseStartTag(s, i)
			if err != nil {
				return nil, err
			}
			n.parent = cur
			if cur == nil {
				if d.root != nil {
					return nil, bad(i, "second root element")
				}
				d.root = n
			} else {
				cur.kids = append(cur.kids, n)
			}
			var ok bool
			if n.ns, ok = n.resolve(n.prefix); !ok {
				return nil, bad(i, "element with an undeclared prefix")
			}
			if selfClosed {
				n.inner, n.outer.end = span{e, e}, e
			} else {
				cur = n
				if depth++; depth > maxDepth {
					return nil, bad(i, "elements nested too deeply")
				}
			}
			i = e
		}
	}
	if cur != nil {
		return nil, bad(len(s), "document ends inside an element")
	}
	if d.root == nil {
		return nil, bad(len(s), "no element at all")
	}
	return d, nil
}

func parseStartTag(s string, i int) (n *node, end int, selfClosed bool, err error) {
	fail := func(pos int, what string) (*node, int, bool, error) {
		return nil, 0, false, fmt.Errorf("byte %d: %s", pos, what)
	}
	p := i + 1
	nameEnd := func(from int) int {
		for from < len(s) && !strings.ContainsRune(" \t\r\n=/><\"'", rune(s[from])) {
			from++
		}
		return from
	}
	space := func(from int) int {
		for from < len(s) && strings.IndexByte(" \t\r\n", s[from]) >= 0 {
			from++
		}
		return from
	}
	e := nameEnd(p)
	if e == p {
		return fail(i, "'<' that starts no tag")
	}
	n = &node{outer: span{start: i}}
	n.prefix, n.local = splitName(s[p:e])
	for p = e; ; {
		p = space(p)
		switch {
		case p >= len(s):
			return fail(i, "start tag without end")
		case s[p] == '>':
			n.inner.start = p + 1
			return n, p + 1, false, nil
		case strings.HasPrefix(s[p:], "/>"):
			return n, p + 2, true, nil
		}
		e = nameEnd(p)
		if e == p {
			return fail(p, "no attribute name where one is needed")
		}
		a := attr{name: span{p, e}}
		a.prefix, a.local = splitName(s[p:e])
		p = space(e)
		if p >= len(s) || s[p] != '=' {
			return fail(p, "attribute without a value")
		}
		p = space(p + 1)
		if p >= len(s) || (s[p] != '"' && s[p] != '\'') {
			return fail(p, "attribute value without quotes")
		}
		j := strings.IndexByte(s[p+1:], s[p])
		if j < 0 {
			return fail(p, "attribute value without end")
		}
		a.val = span{p + 1, p + 1 + j}
		a.value = unescape(s[a.val.start:a.val.end])
		if strings.Contains(s[a.val.start:a.val.end], "<") {
			return fail(p, "'<' inside an attribute value")
		}
		n.attrs = append(n.attrs, a)
		p = a.val.end + 1
	}
}

func splitName(s string) (prefix, local string) {
	if i := strings.IndexByte(s, ':'); i >= 0 {
		return s[:i], s[i+1:]
	}
	return "", s
}

// resolve finds the namespace of a prefix at n; "" is the default one.
func (n *node) resolve(prefix string) (string, bool) {
	if prefix == "xml" {
		return "http://www.w3.org/XML/1998/namespace", true
	}
	for ; n != nil; n = n.parent {
		for _, a := range n.attrs {
			if p, ok := a.isNamespace(); ok && p == prefix {
				return a.value, true
			}
		}
	}
	return "", prefix == ""
}

func (n *node) child(local string) *node {
	if n != nil {
		for _, k := range n.kids {
			if k.local == local {
				return k
			}
		}
	}
	return nil
}

func (n *node) children(local string) []*node {
	var out []*node
	if n != nil {
		for _, k := range n.kids {
			if k.local == local {
				out = append(out, k)
			}
		}
	}
	return out
}

// attr returns the attribute with this local name, whatever its prefix.
func (n *node) attr(local string) (string, bool) {
	if n != nil {
		for _, a := range n.attrs {
			if _, isNS := a.isNamespace(); !isNS && a.local == local {
				return a.value, true
			}
		}
	}
	return "", false
}

// body returns the SOAP Body's first element, nil if there is none.
func (d *document) body() *node {
	if d == nil || d.root == nil || d.root.local != "Envelope" {
		return nil
	}
	if b := d.root.child("Body"); b != nil && len(b.kids) > 0 {
		return b.kids[0]
	}
	return nil
}

func (d *document) isSOAP() bool {
	return d != nil && d.root != nil && d.root.local == "Envelope" &&
		(d.root.ns == nsSOAP11 || d.root.ns == nsSOAP12)
}

func unescape(s string) string {
	if strings.IndexByte(s, '&') < 0 {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '&' {
			if j := strings.IndexByte(s[i:], ';'); j > 0 && j < 12 {
				if r, ok := entity(s[i+1 : i+j]); ok {
					b.WriteRune(r)
					i += j + 1
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func entity(name string) (rune, bool) {
	switch name {
	case "amp":
		return '&', true
	case "lt":
		return '<', true
	case "gt":
		return '>', true
	case "quot":
		return '"', true
	case "apos":
		return '\'', true
	}
	if !strings.HasPrefix(name, "#") {
		return 0, false
	}
	num, base := name[1:], 10
	if strings.HasPrefix(num, "x") {
		num, base = num[1:], 16
	}
	v, err := strconv.ParseUint(num, base, 32)
	if err != nil || v > utf8.MaxRune {
		return 0, false
	}
	return rune(v), true
}

var xmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;",
	`"`, "&quot;", "'", "&#39;", "\t", "&#9;", "\n", "&#10;", "\r", "&#13;")

// escape makes s safe in an attribute value as well as in a text.
func escape(s string) string { return xmlEscaper.Replace(s) }
