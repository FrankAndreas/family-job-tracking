package mail

// Addresses: the header as headerregistry's AddressHeader writes it anew (str(header)), and email.utils' parseaddr and
// getaddresses, which read it, with _parseaddr's AddrlistClass underneath.

import (
	"strings"
)

// addressText is str(header) of From, To and Cc.
func (h *hp) addressText(value string) string {
	var groups []string
	for _, address := range h.addressList(value).kids {
		if address.typ != "address" {
			continue
		}
		if t := address.kids[0]; t.typ == "group" {
			name := displayName(t.kids[0])
			var members []string
			if g := t.kids[2]; g.typ == "group-list" && len(g.kids) > 0 && g.kids[0].typ == "mailbox-list" {
				for _, box := range mailboxes(g.kids[0]) {
					members = append(members, mailboxText(box))
				}
			}
			if strings.ContainsAny(name, specials) {
				name = quoteString(name)
			}
			text := strings.Join(members, ", ")
			if text != "" {
				text = " " + text
			}
			groups = append(groups, name+":"+text+";")
		} else {
			groups = append(groups, mailboxText(t))
		}
	}
	return ReplaceInvalid([]byte(strings.Join(groups, ", ")))
}

// displayName is DisplayName.display_name: the phrase without the white space around it.
func displayName(name *tok) string {
	res := append([]*tok{}, name.kids...)
	if len(res) == 0 {
		return ""
	}
	if res[0].typ == "cfws" {
		res = res[1:]
	} else if res[0].cls == clsList && len(res[0].kids) > 0 && res[0].kids[0].typ == "cfws" {
		res[0] = list("list", res[0].kids[1:]...)
	}
	if len(res) == 0 {
		fail("IndexError: list index out of range")
	}
	if last := res[len(res)-1]; last.typ == "cfws" {
		res = res[:len(res)-1]
	} else if n := len(last.kids); last.cls == clsList && n > 0 && last.kids[n-1].typ == "cfws" {
		res[len(res)-1] = list("list", last.kids[:n-1]...)
	}
	return list("list", res...).value()
}

// mailboxText is str(Address) of a mailbox.
func mailboxText(box *tok) string {
	var display, user, domain string
	if box.typ == "mailbox" {
		spec := box.kids[0]
		if spec.typ == "name-addr" {
			if len(spec.kids) > 1 {
				display = displayName(spec.kids[0])
			}
			angle := spec.kids[len(spec.kids)-1]
			spec = nil
			for _, k := range angle.kids {
				if k.typ == "addr-spec" {
					spec = k
					break
				}
			}
		}
		if spec != nil {
			user = localText(spec.kids[0])
			if len(spec.kids) == 3 {
				domain = strings.Join(splitSpace(spec.kids[2].value()), "")
			}
		}
	}
	if strings.ContainsAny(display+user+domain, "\r\n") {
		fail("ValueError: invalid arguments; address parts cannot contain CR or LF")
	}
	if strings.ContainsAny(user, dotAtomEnds) {
		user = quoteString(user)
	}
	address := user
	switch {
	case domain != "":
		address += "@" + domain
	case user == "":
		address = "<>"
	}
	if display == "" {
		return address
	}
	if strings.ContainsAny(display, specials) {
		display = quoteString(display)
	}
	if address == "<>" {
		address = ""
	}
	return display + " <" + address + ">"
}

// The specials of _parseaddr, which reads a backslash as part of a word.
const (
	addrSpecials  = `()<>@,:;."[]`
	addrLWS       = " \t"
	addrFWS       = " \t\r\n"
	addrAtomEnds  = addrSpecials + addrFWS
	addrPhraseEnd = `()<>@,:;"[]` + addrFWS
)

type addrPair struct{ name, address string }

// addrList is _parseaddr.AddrlistClass.
type addrList struct {
	field    string
	pos      int
	comments []string
	nesting  depth
}

func (a *addrList) at(set string) bool { return a.pos < len(a.field) && in(a.field[a.pos], set) }

func (a *addrList) is(c byte) bool { return a.pos < len(a.field) && a.field[a.pos] == c }

func (a *addrList) gotoNext() string {
	var ws []byte
	for a.pos < len(a.field) {
		if a.at(addrLWS + "\n\r") {
			if !a.at("\n\r") {
				ws = append(ws, a.field[a.pos])
			}
			a.pos++
		} else if a.is('(') {
			a.comments = append(a.comments, a.comment())
		} else {
			break
		}
	}
	return string(ws)
}

func (a *addrList) all() []addrPair {
	var out []addrPair
	for a.pos < len(a.field) {
		before := a.pos
		if found := a.address(); len(found) > 0 {
			out = append(out, found...)
		} else {
			out = append(out, addrPair{})
		}
		if a.pos <= before {
			fail("ValueError: addresses can't be read")
		}
	}
	return out
}

func (a *addrList) address() []addrPair {
	a.comments = nil
	a.gotoNext()
	oldPos, oldComments := a.pos, a.comments
	phrases := a.phraseList()
	a.gotoNext()
	var out []addrPair
	switch {
	case a.pos >= len(a.field):
		if len(phrases) > 0 {
			out = []addrPair{{strings.Join(a.comments, " "), phrases[0]}}
		}
	case a.at(".@"):
		// Only an address: read it again as one
		a.pos, a.comments = oldPos, oldComments
		spec := a.addrSpec()
		out = []addrPair{{strings.Join(a.comments, " "), spec}}
	case a.is(':'):
		a.nesting.down()
		a.pos++
		for a.pos < len(a.field) {
			a.gotoNext()
			if a.is(';') {
				a.pos++
				break
			}
			out = append(out, a.address()...)
		}
		a.nesting.up()
	case a.is('<'):
		route := a.routeAddr()
		name := strings.Join(phrases, " ")
		if len(a.comments) > 0 {
			name += " (" + strings.Join(a.comments, " ") + ")"
		}
		out = []addrPair{{name, route}}
	default:
		if len(phrases) > 0 {
			out = []addrPair{{strings.Join(a.comments, " "), phrases[0]}}
		} else if a.at(addrSpecials) {
			a.pos++
		}
	}
	a.gotoNext()
	if a.is(',') {
		a.pos++
	}
	return out
}

func (a *addrList) routeAddr() string {
	expectRoute := false
	a.pos++
	a.gotoNext()
	out := ""
	for a.pos < len(a.field) {
		if expectRoute {
			a.domain()
			expectRoute = false
		} else if a.is('>') {
			a.pos++
			break
		} else if a.is('@') {
			a.pos++
			expectRoute = true
		} else if a.is(':') {
			a.pos++
		} else {
			out = a.addrSpec()
			a.pos++
			break
		}
		a.gotoNext()
	}
	return out
}

func (a *addrList) addrSpec() string {
	var parts []string
	dropBlank := func() {
		if n := len(parts); n > 0 && strip(parts[n-1]) == "" {
			parts = parts[:n-1]
		}
	}
	a.gotoNext()
	for a.pos < len(a.field) {
		keepSpace := true
		if a.is('.') {
			dropBlank()
			parts = append(parts, ".")
			a.pos++
			keepSpace = false
		} else if a.is('"') {
			parts = append(parts, `"`+quote(a.quoted())+`"`)
		} else if a.at(addrAtomEnds) {
			dropBlank()
			break
		} else {
			parts = append(parts, a.atom(addrAtomEnds))
		}
		if ws := a.gotoNext(); keepSpace && ws != "" {
			parts = append(parts, ws)
		}
	}
	if !a.is('@') {
		return strings.Join(parts, "")
	}
	parts = append(parts, "@")
	a.pos++
	a.gotoNext()
	domain := a.domain()
	if domain == "" {
		return ""
	}
	return strings.Join(parts, "") + domain
}

func (a *addrList) domain() string {
	var out strings.Builder
	for a.pos < len(a.field) {
		if a.at(addrLWS) {
			a.pos++
		} else if a.is('(') {
			a.comments = append(a.comments, a.comment())
		} else if a.is('[') {
			out.WriteString("[" + a.delimited('[', "]\r", false) + "]")
		} else if a.is('.') {
			a.pos++
			out.WriteByte('.')
		} else if a.is('@') {
			return ""
		} else if a.at(addrAtomEnds) {
			break
		} else {
			out.WriteString(a.atom(addrAtomEnds))
		}
	}
	return out.String()
}

func (a *addrList) delimited(begin byte, ends string, comments bool) string {
	if !a.is(begin) {
		return ""
	}
	var out strings.Builder
	quoted := false
	a.pos++
	for a.pos < len(a.field) {
		if quoted {
			out.WriteByte(a.field[a.pos])
			quoted = false
		} else if a.at(ends) {
			a.pos++
			break
		} else if comments && a.is('(') {
			out.WriteString(a.comment())
			continue
		} else if a.is('\\') {
			quoted = true
		} else {
			out.WriteByte(a.field[a.pos])
		}
		a.pos++
	}
	return out.String()
}

func (a *addrList) quoted() string { return a.delimited('"', "\"\r", false) }

func (a *addrList) comment() string {
	a.nesting.down()
	defer a.nesting.up()
	return a.delimited('(', ")\r", true)
}

func (a *addrList) atom(ends string) string {
	start := a.pos
	for a.pos < len(a.field) && !a.at(ends) {
		a.pos++
	}
	return a.field[start:a.pos]
}

func (a *addrList) phraseList() []string {
	var out []string
	for a.pos < len(a.field) {
		if a.at(addrFWS) {
			a.pos++
		} else if a.is('"') {
			out = append(out, a.quoted())
		} else if a.is('(') {
			a.comments = append(a.comments, a.comment())
		} else if a.at(addrPhraseEnd) {
			break
		} else {
			out = append(out, a.atom(addrPhraseEnd))
		}
	}
	return out
}

// escaped walks the bytes of s, telling those after a backslash apart.
func escaped(s string, visit func(pos int, c byte, escaped bool)) {
	escape := false
	for i := 0; i < len(s); i++ {
		switch {
		case escape:
			visit(i, s[i], true)
			escape = false
		case s[i] == '\\':
			escape = true
		default:
			visit(i, s[i], false)
		}
	}
}

func stripQuotedNames(s string) string {
	if !strings.Contains(s, `"`) {
		return s
	}
	var out strings.Builder
	start, open := 0, -1
	escaped(s, func(pos int, c byte, isEscaped bool) {
		if c != '"' || isEscaped {
			return
		}
		if open < 0 {
			open = pos
			return
		}
		if start != open {
			out.WriteString(s[start:open])
		}
		start, open = pos+1, -1
	})
	out.WriteString(s[start:])
	return out.String()
}

func preCheck(v string) string {
	opens, closed := 0, false
	escaped(stripQuotedNames(v), func(_ int, c byte, isEscaped bool) {
		switch {
		case isEscaped:
		case c == '(':
			opens++
		case c == ')':
			opens--
			closed = closed || opens < 0
		}
	})
	if closed || opens != 0 {
		return "('', '')"
	}
	return v
}

func parseAddresses(field string) []addrPair {
	out := (&addrList{field: field}).all()
	for i := range out {
		if strings.Contains(out[i].address, "[") {
			out[i] = addrPair{}
		}
	}
	return out
}

// ParseAddr is parseaddr(value)[1]: the address of a header that names one.
func ParseAddr(value string) string {
	found := parseAddresses(preCheck(value))
	if len(found) != 1 {
		return ""
	}
	return found[0].address
}

// Addresses are the addresses getaddresses finds in the headers' values; none at all if their number isn't the one the
// commas promise.
func Addresses(values []string) []string {
	checked := make([]string, len(values))
	expected := 0
	for i, v := range values {
		checked[i] = preCheck(v)
		expected += 1 + strings.Count(stripQuotedNames(checked[i]), ",")
	}
	found := parseAddresses(strings.Join(checked, ", "))
	if len(found) != expected {
		return nil
	}
	var out []string
	for _, p := range found {
		if p.address != "" {
			out = append(out, p.address)
		}
	}
	return out
}
