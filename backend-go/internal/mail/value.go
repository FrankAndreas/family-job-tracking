package mail

// Python 3.15's email._header_value_parser, as far as policy.default reads the headers of this app: unstructured text,
// phrases and words, address lists and message ids. Names follow Python's. A parser that returns false is one that
// raised HeaderParseError. Text is read byte by byte: all that has a meaning here is ASCII, and Python too sees the other
// bytes as they are (surrogates).

import (
	"regexp"
	"strings"
)

const (
	wsp         = " \t"
	cfwsLeader  = " \t("
	specials    = `()<>@,:;.\"[]`
	atomEnds    = specials + wsp
	dotAtomEnds = `()<>@,:;\"[]` + wsp
	phraseEnds  = `)<>@,:;\[]`
	// What str.lstrip takes of the bytes a header's parsers see
	pySpace = "\t\n\v\f\r\x1c\x1d\x1e\x1f "
)

// How a token's value differs from its text.
const (
	clsList  = iota // made of tokens
	clsValue        // a terminal: its value is its text
	clsSpace        // white space: its value is one blank
	clsEW           // white space between encoded words: neither text nor value
)

// tok is a TokenList or Terminal of Python's parse tree.
type tok struct {
	typ  string
	text string
	kids []*tok
	cls  int
	// of a MIME parameter
	sectioned, extended bool
	section             int
	charset             string
}

func list(typ string, kids ...*tok) *tok { return &tok{typ: typ, kids: kids} }

func term(typ, text string) *tok { return &tok{typ: typ, text: text, cls: clsValue} }

func space(typ, text string) *tok { return &tok{typ: typ, text: text, cls: clsSpace} }

func (t *tok) add(k *tok) { t.kids = append(t.kids, k) }

// lead puts the white space or comments before a token into it (token[:0] = [leader]).
func (t *tok) lead(leader *tok) {
	if leader != nil {
		t.kids = append([]*tok{leader}, t.kids...)
	}
}

// str is str(token).
func (t *tok) str() string {
	var sb strings.Builder
	t.write(&sb)
	return sb.String()
}

func (t *tok) write(sb *strings.Builder) {
	switch {
	case t.cls == clsEW:
	case t.cls != clsList:
		sb.WriteString(t.text)
	case t.typ == "comment":
		sb.WriteByte('(')
		for _, k := range t.kids {
			if k.typ == "comment" {
				k.write(sb)
				continue
			}
			sb.WriteString(strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`).Replace(k.str()))
		}
		sb.WriteByte(')')
	case t.typ == "bare-quoted-string":
		sb.WriteString(quoteString(t.value()))
	default:
		for _, k := range t.kids {
			k.write(sb)
		}
	}
}

// value is token.value: comments and white space count as one blank, quotes not at all.
func (t *tok) value() string {
	var sb strings.Builder
	t.writeValue(&sb)
	return sb.String()
}

func (t *tok) writeValue(sb *strings.Builder) {
	switch {
	case t.cls == clsValue:
		sb.WriteString(t.text)
	case t.cls == clsSpace || t.typ == "cfws" || t.typ == "comment":
		sb.WriteByte(' ')
	case t.cls == clsEW:
	case t.typ == "bare-quoted-string":
		for _, k := range t.kids {
			k.write(sb)
		}
	default:
		for _, k := range t.kids {
			k.writeValue(sb)
		}
	}
}

func quoteString(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

func in(c byte, set string) bool { return strings.IndexByte(set, c) >= 0 }

func starts(value, set string) bool { return value != "" && in(value[0], set) }

// until is how much of value comes before the first byte of ends.
func until(value, ends string) int {
	if i := strings.IndexAny(value, ends); i >= 0 {
		return i
	}
	return len(value)
}

// wsSplit is _wsp_splitter(value, 1): the text before the first blank, and the rest with it.
func wsSplit(value string) (string, string) {
	i := until(value, wsp)
	return value[:i], value[i:]
}

// depth bounds how deep comments and groups nest: Python gives up too (RecursionError).
type depth int

const maxNesting = 100

func (d *depth) down() {
	*d++
	if *d > maxNesting {
		limit("nested too deep")
	}
}

func (d *depth) up() { *d-- }

// hp parses one header.
type hp struct{ nesting depth }

func getFWS(value string) (*tok, string) {
	rest := strings.TrimLeft(value, pySpace)
	return space("fws", value[:len(value)-len(rest)]), rest
}

// The outcomes of an encoded word
const (
	ewOK      = iota
	ewNone    // HeaderParseError: no end
	ewInvalid // _InvalidEwError: it can't be decoded
)

func getEncodedWord(value, terminal string) (*tok, string, int) {
	body := value[2:]
	word, remainder, found := strings.Cut(body, "?=")
	if !found {
		return nil, value, ewNone
	}
	// "=?utf-8?q?=C3...": that "?=" was the start of the text
	if len(remainder) > 1 && isHex(remainder[0]) && isHex(remainder[1]) && strings.Count(word, "?") < 2 {
		rest, after, _ := strings.Cut(remainder, "?=")
		word, remainder = word+"?="+rest, after
	}
	text, ok := decodeWord(word)
	if !ok {
		return nil, value, ewInvalid
	}
	ew := list("encoded-word")
	for text != "" {
		if in(text[0], wsp) {
			var t *tok
			t, text = getFWS(text)
			ew.add(t)
			continue
		}
		var chars string
		chars, text = wsSplit(text)
		ew.add(term(terminal, chars))
	}
	return ew, remainder, ewOK
}

var rfc2047 = regexp.MustCompile(`=\?[^?]*\?[qQbB]\?.*?\?=`)

func (h *hp) unstructured(value string) *tok {
	out := list("unstructured")
	for value != "" {
		if in(value[0], wsp) {
			var t *tok
			t, value = getFWS(value)
			out.add(t)
			continue
		}
		valid := true
		if strings.HasPrefix(value, "=?") {
			t, rest, state := getEncodedWord(value, "utext")
			if state == ewOK {
				n := len(out.kids)
				haveWS := n == 0 || out.kids[n-1].typ == "fws"
				if haveWS && n > 1 && out.kids[n-2].typ == "encoded-word" {
					out.kids[n-1] = &tok{typ: "fws", cls: clsEW}
				}
				out.add(t)
				value = rest
				continue
			}
			valid = state != ewInvalid
		}
		word, rest := wsSplit(value)
		// An encoded word in the middle of a word starts a token of its own
		if valid && rfc2047.MatchString(word) {
			i := strings.Index(value, "=?")
			word, rest = value[:i], value[i:]
		}
		out.add(term("utext", word))
		value = rest
	}
	return out
}

// ptext is _get_ptext_to_endchars: the text up to a blank or one of ends, quoted pairs undone.
func ptext(value, ends string) (string, string) {
	fragment, rest := wsSplit(value)
	if fragment == "" {
		return "", value
	}
	var out strings.Builder
	escape := false
	pos := 0
	for ; pos < len(fragment); pos++ {
		c := fragment[pos]
		if c == '\\' {
			if !escape {
				escape = true
				continue
			}
			escape = false
		}
		if escape {
			escape = false
		} else if in(c, ends) {
			break
		}
		out.WriteByte(c)
	}
	return out.String(), fragment[pos:] + rest
}

func qcontent(value string) (*tok, string) {
	text, rest := ptext(value, `"`)
	return term("ptext", text), rest
}

func (h *hp) bareQuotedString(value string) (*tok, string) {
	bare := list("bare-quoted-string")
	value = value[1:]
	if starts(value, `"`) {
		return bare, value[1:]
	}
	for value != "" && value[0] != '"' {
		var t *tok
		switch {
		case in(value[0], wsp):
			t, value = getFWS(value)
		case strings.HasPrefix(value, "=?"):
			word, rest, state := getEncodedWord(value, "vtext")
			if state != ewOK {
				t, value = qcontent(value)
				break
			}
			t, value = word, rest
			if n := len(bare.kids); n > 1 && bare.kids[n-1].typ == "fws" && bare.kids[n-2].typ == "encoded-word" {
				bare.kids[n-1] = &tok{typ: "fws", cls: clsEW}
			}
		default:
			t, value = qcontent(value)
		}
		bare.add(t)
	}
	if value == "" {
		return bare, ""
	}
	return bare, value[1:]
}

func (h *hp) comment(value string) (*tok, string) {
	h.nesting.down()
	defer h.nesting.up()
	comment := list("comment")
	value = value[1:]
	for value != "" && value[0] != ')' {
		var t *tok
		switch {
		case in(value[0], wsp):
			t, value = getFWS(value)
		case value[0] == '(':
			t, value = h.comment(value)
		default:
			var text string
			text, value = ptext(value, "()")
			t = space("ptext", text)
		}
		comment.add(t)
	}
	if value == "" {
		return comment, ""
	}
	return comment, value[1:]
}

func (h *hp) cfws(value string) (*tok, string) {
	out := list("cfws")
	for starts(value, cfwsLeader) {
		var t *tok
		if value[0] == '(' {
			t, value = h.comment(value)
		} else {
			t, value = getFWS(value)
		}
		out.add(t)
	}
	return out, value
}

// optCFWS is the white space and comments at the start of value, nil for none.
func (h *hp) optCFWS(value string) (*tok, string) {
	if !starts(value, cfwsLeader) {
		return nil, value
	}
	return h.cfws(value)
}

// trailing adds the white space and comments that follow to t, and returns what comes after them.
func (h *hp) trailing(t *tok, value string) string {
	c, rest := h.optCFWS(value)
	if c != nil {
		t.add(c)
	}
	return rest
}

func (h *hp) quotedString(value string) (*tok, string) {
	quoted := list("quoted-string")
	c, value := h.optCFWS(value)
	if c != nil {
		quoted.add(c)
	}
	if !starts(value, `"`) {
		fail("HeaderParseError: expected a quoted string")
	}
	bare, value := h.bareQuotedString(value)
	quoted.add(bare)
	return quoted, h.trailing(quoted, value)
}

// run is a token of the bytes up to one of ends; false for none.
func run(typ, value, ends string) (*tok, string, bool) {
	n := until(value, ends)
	if n == 0 {
		return nil, value, false
	}
	return term(typ, value[:n]), value[n:], true
}

func (h *hp) atom(value string) (*tok, string, bool) {
	atom := list("atom")
	c, value := h.optCFWS(value)
	if c != nil {
		atom.add(c)
	}
	if starts(value, atomEnds) {
		return nil, value, false
	}
	var t *tok
	if strings.HasPrefix(value, "=?") {
		if word, rest, state := getEncodedWord(value, "vtext"); state == ewOK {
			t, value = word, rest
		}
	}
	if t == nil {
		var ok bool
		if t, value, ok = run("atext", value, atomEnds); !ok {
			return nil, value, false
		}
	}
	atom.add(t)
	return atom, h.trailing(atom, value), true
}

func dot() *tok { return term("dot", ".") }

func (h *hp) dotAtomText(value string) (*tok, string, bool) {
	text := list("dot-atom-text")
	if value == "" || in(value[0], atomEnds) {
		return nil, value, false
	}
	for value != "" && !in(value[0], atomEnds) {
		t, rest, _ := run("atext", value, atomEnds)
		text.add(t)
		value = rest
		if starts(value, ".") {
			text.add(dot())
			value = value[1:]
		}
	}
	if text.kids[len(text.kids)-1].typ == "dot" {
		return nil, value, false
	}
	return text, value, true
}

func (h *hp) dotAtom(value string) (*tok, string, bool) {
	atom := list("dot-atom")
	c, value := h.optCFWS(value)
	if c != nil {
		atom.add(c)
	}
	var t *tok
	if strings.HasPrefix(value, "=?") {
		if word, rest, state := getEncodedWord(value, "vtext"); state == ewOK {
			t, value = word, rest
		}
	}
	if t == nil {
		var ok bool
		if t, value, ok = h.dotAtomText(value); !ok {
			return nil, value, false
		}
	}
	atom.add(t)
	return atom, h.trailing(atom, value), true
}

func (h *hp) word(value string) (*tok, string, bool) {
	if value == "" {
		fail("IndexError: string index out of range")
	}
	leader, value := h.optCFWS(value)
	if value == "" {
		return nil, value, false
	}
	var t *tok
	switch {
	case value[0] == '"':
		t, value = h.quotedString(value)
	case in(value[0], specials):
		return nil, value, false
	default:
		var ok bool
		if t, value, ok = h.atom(value); !ok {
			return nil, value, false
		}
	}
	t.lead(leader)
	return t, value, true
}

func (h *hp) phrase(value string) (*tok, string, bool) {
	phrase := list("phrase")
	if value != "" {
		if t, rest, ok := h.word(value); ok {
			phrase.add(t)
			value = rest
		}
	}
	for value != "" && !in(value[0], phraseEnds) {
		if value[0] == '.' {
			phrase.add(dot())
			value = value[1:]
			continue
		}
		t, rest, ok := h.word(value)
		switch {
		case ok:
			// White space between two encoded words is none
			if n := len(phrase.kids); len(t.kids) > 0 && t.kids[0].typ == "encoded-word" && n > 0 {
				last := phrase.kids[n-1]
				if m := len(last.kids); last.typ == "atom" && m > 1 && last.kids[m-2].typ == "encoded-word" &&
					last.kids[m-1].typ == "cfws" && !hasComment(last.kids[m-1]) {
					last.kids[m-1] = &tok{typ: "fws", cls: clsEW}
				}
			}
		case starts(value, cfwsLeader):
			t, rest = h.cfws(value)
		default:
			return nil, value, false
		}
		phrase.add(t)
		value = rest
	}
	return phrase, value, true
}

func hasComment(cfws *tok) bool {
	for _, k := range cfws.kids {
		if k.typ == "comment" {
			return true
		}
	}
	return false
}

func (h *hp) localPart(value string) (*tok, string, bool) {
	leader, value := h.optCFWS(value)
	if value == "" {
		return nil, value, false
	}
	t, rest, ok := h.dotAtom(value)
	if !ok {
		t, rest, ok = h.word(value)
	}
	if !ok {
		if value[0] != '\\' && in(value[0], phraseEnds) {
			return nil, value, false
		}
		t, rest = list("empty"), value
	}
	value = rest
	t.lead(leader)
	local := list("local-part", t)
	if value != "" && (value[0] == '\\' || !in(value[0], phraseEnds)) {
		obs, rest, ok := h.obsLocalPart(local.str() + value)
		if !ok {
			return nil, value, false
		}
		local.kids[0], value = obs, rest
	}
	return local, value, true
}

func (h *hp) obsLocalPart(value string) (*tok, string, bool) {
	out := list("obs-local-part")
	for value != "" && (value[0] == '\\' || !in(value[0], phraseEnds)) {
		if value[0] == '.' {
			out.add(dot())
			value = value[1:]
			continue
		}
		if value[0] == '\\' {
			out.add(term("misplaced-special", value[:1]))
			value = value[1:]
			continue
		}
		t, rest, ok := h.word(value)
		if !ok {
			if !in(value[0], cfwsLeader) {
				return nil, value, false
			}
			t, rest = h.cfws(value)
		}
		out.add(t)
		value = rest
	}
	return out, value, len(out.kids) > 0
}

// localText is LocalPart.local_part: the white space and comments around the dots don't count.
func localText(local *tok) string {
	res := []*tok{dot()}
	last, lastList := res[0], false
	tokens := append(append([]*tok{}, local.kids[0].kids...), dot())
	for _, t := range tokens {
		if t.typ == "cfws" {
			continue
		}
		if n := len(last.kids); lastList && t.typ == "dot" && n > 0 && last.kids[n-1].typ == "cfws" {
			res[len(res)-1] = list("list", last.kids[:n-1]...)
		}
		isList := t.cls == clsList
		if isList && last.typ == "dot" && len(t.kids) > 0 && t.kids[0].typ == "cfws" {
			res = append(res, list("list", t.kids[1:]...))
		} else {
			res = append(res, t)
		}
		last, lastList = res[len(res)-1], isList
	}
	if len(res) < 2 {
		return ""
	}
	return list("list", res[1:len(res)-1]...).value()
}

func (h *hp) domainLiteral(value string) (*tok, string, bool) {
	literal := list("domain-literal")
	c, value := h.optCFWS(value)
	if c != nil {
		literal.add(c)
	}
	if !starts(value, "[") {
		return nil, value, false
	}
	value = value[1:]
	literal.add(term("domain-literal-start", "["))
	ended := func() bool {
		if value == "" {
			literal.add(term("domain-literal-end", "]"))
		}
		return value == ""
	}
	fws := func() {
		if starts(value, wsp) {
			var t *tok
			t, value = getFWS(value)
			literal.add(t)
		}
	}
	if ended() {
		return literal, value, true
	}
	fws()
	text, value2 := ptext(value, "[]")
	value = value2
	literal.add(term("ptext", text))
	if ended() {
		return literal, value, true
	}
	fws()
	if ended() {
		return literal, value, true
	}
	if value[0] != ']' {
		return nil, value, false
	}
	literal.add(term("domain-literal-end", "]"))
	return literal, h.trailing(literal, value[1:]), true
}

func (h *hp) domain(value string) (*tok, string, bool) {
	domain := list("domain")
	leader, value := h.optCFWS(value)
	if value == "" {
		return nil, value, false
	}
	if value[0] == '[' {
		t, rest, ok := h.domainLiteral(value)
		if !ok {
			return nil, value, false
		}
		t.lead(leader)
		domain.add(t)
		return domain, rest, true
	}
	t, rest, ok := h.dotAtom(value)
	if !ok {
		if t, rest, ok = h.atom(value); !ok {
			return nil, value, false
		}
	}
	value = rest
	if starts(value, "@") {
		return nil, value, false
	}
	t.lead(leader)
	domain.add(t)
	if starts(value, ".") {
		if domain.kids[0].typ == "dot-atom" {
			domain.kids = append([]*tok{}, domain.kids[0].kids...)
		}
		for starts(value, ".") {
			domain.add(dot())
			if t, value, ok = h.atom(value[1:]); !ok {
				return nil, value, false
			}
			domain.add(t)
		}
	}
	return domain, value, true
}

func (h *hp) addrSpec(value string) (*tok, string, bool) {
	local, value, ok := h.localPart(value)
	if !ok {
		return nil, value, false
	}
	spec := list("addr-spec", local)
	if !starts(value, "@") {
		return spec, value, true
	}
	spec.add(term("address-at-symbol", "@"))
	domain, value, ok := h.domain(value[1:])
	if !ok {
		return nil, value, false
	}
	spec.add(domain)
	return spec, value, true
}

func (h *hp) obsRoute(value string) (*tok, string, bool) {
	route := list("obs-route")
	separator := func() {
		route.add(term("list-separator", ","))
		value = value[1:]
	}
	comments := func() {
		if starts(value, cfwsLeader) {
			var t *tok
			t, value = h.cfws(value)
			route.add(t)
		}
	}
	at := func() bool {
		route.add(term("route-component-marker", "@"))
		domain, rest, ok := h.domain(value[1:])
		if ok {
			route.add(domain)
			value = rest
		}
		return ok
	}
	for value != "" && (value[0] == ',' || in(value[0], cfwsLeader)) {
		if value[0] == ',' {
			separator()
		} else {
			comments()
		}
	}
	if !starts(value, "@") || !at() {
		return nil, value, false
	}
	for starts(value, ",") {
		separator()
		if value == "" {
			break
		}
		comments()
		if value == "" {
			break
		}
		if value[0] == '@' && !at() {
			return nil, value, false
		}
	}
	if !starts(value, ":") {
		return nil, value, false
	}
	route.add(term("end-of-obs-route-marker", ":"))
	return route, value[1:], true
}

func (h *hp) angleAddr(value string) (*tok, string, bool) {
	angle := list("angle-addr")
	c, value := h.optCFWS(value)
	if c != nil {
		angle.add(c)
	}
	if !starts(value, "<") {
		return nil, value, false
	}
	angle.add(term("angle-addr-start", "<"))
	value = value[1:]
	if starts(value, ">") {
		angle.add(term("angle-addr-end", ">"))
		return angle, value[1:], true
	}
	spec, rest, ok := h.addrSpec(value)
	if !ok {
		route, after, ok := h.obsRoute(value)
		if !ok {
			return nil, value, false
		}
		angle.add(route)
		if spec, rest, ok = h.addrSpec(after); !ok {
			return nil, value, false
		}
	}
	angle.add(spec)
	value = rest
	if starts(value, ">") {
		value = value[1:]
	}
	angle.add(term("angle-addr-end", ">"))
	return angle, h.trailing(angle, value), true
}

func (h *hp) nameAddr(value string) (*tok, string, bool) {
	out := list("name-addr")
	if value == "" {
		return nil, value, false
	}
	leader, value := h.optCFWS(value)
	if value == "" {
		return nil, value, false
	}
	if value[0] != '<' {
		if in(value[0], phraseEnds) {
			return nil, value, false
		}
		name, rest, ok := h.phrase(value)
		if !ok || rest == "" {
			return nil, value, false
		}
		value = rest
		if leader != nil {
			if len(name.kids) == 0 {
				fail("IndexError: list index out of range")
			}
			if name.kids[0].cls == clsList {
				name.kids[0].lead(leader)
			} else {
				name.lead(leader)
			}
			leader = nil
		}
		name.typ = "display-name"
		out.add(name)
	}
	angle, value, ok := h.angleAddr(value)
	if !ok {
		return nil, value, false
	}
	angle.lead(leader)
	out.add(angle)
	return out, value, true
}

// mailbox is Mailbox; InvalidMailbox, which has no address, has the type "invalid-mailbox".
func (h *hp) mailbox(value string) (*tok, string, bool) {
	t, rest, ok := h.nameAddr(value)
	if !ok {
		if t, rest, ok = h.addrSpec(value); !ok {
			return nil, value, false
		}
	}
	return list("mailbox", t), rest, true
}

// invalidMailbox reads what is no address, up to one of ends.
func (h *hp) invalidMailbox(value, ends string) (*tok, string, bool) {
	out := list("invalid-mailbox")
	for value != "" && !in(value[0], ends) {
		if in(value[0], phraseEnds) {
			out.add(term("misplaced-special", value[:1]))
			value = value[1:]
			continue
		}
		t, rest, ok := h.phrase(value)
		if !ok || len(rest) >= len(value) {
			return nil, value, false
		}
		out.add(t)
		value = rest
	}
	return out, value, true
}

func separator() *tok { return term("list-separator", ",") }

func (h *hp) mailboxList(value string) (*tok, string, bool) {
	out := list("mailbox-list")
	for value != "" && value[0] != ';' {
		if t, rest, ok := h.mailbox(value); ok {
			out.add(t)
			value = rest
		} else {
			leader, rest := h.optCFWS(value)
			switch {
			case leader != nil && (rest == "" || in(rest[0], ",;")):
				out.add(leader)
				value = rest
			case leader == nil && rest[0] == ',':
			default:
				bad, after, ok := h.invalidMailbox(rest, ",;")
				if !ok {
					return nil, value, false
				}
				bad.lead(leader)
				out.add(bad)
				value = after
			}
		}
		if value != "" && !in(value[0], ",;") {
			if len(out.kids) == 0 {
				fail("IndexError: list index out of range")
			}
			bad, after, ok := h.invalidMailbox(value, ",;")
			if !ok {
				return nil, value, false
			}
			out.kids[len(out.kids)-1].kids = append(out.kids[len(out.kids)-1].kids, bad.kids...)
			value = after
		}
		if starts(value, ",") {
			out.add(separator())
			value = value[1:]
		}
	}
	return out, value, true
}

func mailboxes(list *tok) []*tok {
	var out []*tok
	for _, k := range list.kids {
		if k.typ == "mailbox" || k.typ == "invalid-mailbox" {
			out = append(out, k)
		}
	}
	return out
}

func (h *hp) groupList(value string) (*tok, string, bool) {
	out := list("group-list")
	if value == "" {
		return out, value, true
	}
	leader, value := h.optCFWS(value)
	if leader != nil && (value == "" || value[0] == ';') {
		out.add(leader)
		return out, value, true
	}
	boxes, value, ok := h.mailboxList(value)
	if !ok {
		return nil, value, false
	}
	if len(mailboxes(boxes)) == 0 {
		if leader != nil {
			out.add(leader)
		}
		out.kids = append(out.kids, boxes.kids...)
		return out, value, true
	}
	boxes.lead(leader)
	out.add(boxes)
	return out, value, true
}

func (h *hp) group(value string) (*tok, string, bool) {
	group := list("group")
	name, value, ok := h.phrase(value)
	if !ok || !starts(value, ":") {
		return nil, value, false
	}
	name.typ = "display-name"
	group.add(name)
	group.add(term("group-display-name-terminator", ":"))
	value = value[1:]
	if starts(value, ";") {
		group.add(term("group-terminator", ";"))
		return group, value[1:], true
	}
	members, value, ok := h.groupList(value)
	if !ok || value != "" && value[0] != ';' {
		return nil, value, false
	}
	group.add(members)
	group.add(term("group-terminator", ";"))
	if value != "" {
		value = value[1:]
	}
	return group, h.trailing(group, value), true
}

func (h *hp) address(value string) (*tok, string, bool) {
	t, rest, ok := h.group(value)
	if !ok {
		if t, rest, ok = h.mailbox(value); !ok {
			return nil, value, false
		}
	}
	return list("address", t), rest, true
}

// addressList is get_address_list: the kids of type "address" are the addresses.
func (h *hp) addressList(value string) *tok {
	out := list("address-list")
	invalid := func(value string, leader *tok) string {
		bad, rest, ok := h.invalidMailbox(value, ",")
		if !ok {
			fail("HeaderParseError: invalid address list")
		}
		bad.lead(leader)
		out.add(list("address", bad))
		return rest
	}
	for value != "" {
		if t, rest, ok := h.address(value); ok {
			out.add(t)
			value = rest
		} else {
			leader, rest := h.optCFWS(value)
			switch {
			case leader != nil && (rest == "" || rest[0] == ','):
				out.add(leader)
				value = rest
			case leader == nil && rest[0] == ',':
			default:
				value = invalid(rest, leader)
			}
		}
		if value != "" && value[0] != ',' {
			value = invalid(value, nil)
		}
		if value != "" {
			out.add(separator())
			value = value[1:]
		}
	}
	return out
}

func (h *hp) msgID(value string) (*tok, bool) {
	id := list("msg-id")
	c, value := h.optCFWS(value)
	if c != nil {
		id.add(c)
	}
	if !starts(value, "<") {
		return nil, false
	}
	id.add(term("msg-id-start", "<"))
	value = value[1:]
	left, rest, ok := h.dotAtomText(value)
	if !ok {
		if left, rest, ok = h.obsLocalPart(value); !ok {
			return nil, false
		}
	}
	id.add(left)
	value = rest
	if !starts(value, "@") {
		if starts(value, ">") {
			id.add(term("msg-id-end", ">"))
		}
		return id, true
	}
	id.add(term("address-at-symbol", "@"))
	value = value[1:]
	right, rest, ok := h.dotAtomText(value)
	if !ok {
		if right, rest, ok = noFoldLiteral(value); !ok {
			if right, rest, ok = h.domain(value); !ok {
				return nil, false
			}
		}
	}
	id.add(right)
	value = strings.TrimPrefix(rest, ">")
	id.add(term("msg-id-end", ">"))
	// What follows the comments after it is left out
	h.trailing(id, value)
	return id, true
}

func noFoldLiteral(value string) (*tok, string, bool) {
	if !starts(value, "[") {
		return nil, value, false
	}
	text, value := ptext(value[1:], "[]")
	if !starts(value, "]") {
		return nil, value, false
	}
	return list("no-fold-literal", term("start", "["), term("ptext", text), term("end", "]")), value[1:], true
}

// messageID is parse_message_id: one that is none is read as unstructured text.
func (h *hp) messageID(value string) *tok {
	if id, ok := h.msgID(value); ok {
		return id
	}
	return h.unstructured(value)
}
