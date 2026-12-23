package mail

// The MIME headers: Content-Type, Content-Disposition and Content-Transfer-Encoding, as _header_value_parser reads them,
// and their parameters as Message.get_param takes them out of the header written anew.

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	tspecials         = `()<>@,:;\"[]/?=`
	tokenEnds         = tspecials + wsp
	attributeEnds     = tspecials + "*'%" + wsp
	extAttributeEnds  = tspecials + "*'" + wsp
	maxParameterDigit = 6
)

// cfwsToken is [CFWS] 1*(bytes but ends) [CFWS]: get_token, get_attribute and get_extended_attribute.
func (h *hp) cfwsToken(typ, textType, value, ends string) (*tok, string, bool) {
	out := list(typ)
	c, value := h.optCFWS(value)
	if c != nil {
		out.add(c)
	}
	t, value, ok := run(textType, value, ends)
	if !ok {
		return nil, value, false
	}
	out.add(t)
	return out, h.trailing(out, value), true
}

func (h *hp) token(value string) (*tok, string, bool) {
	return h.cfwsToken("token", "ttext", value, tokenEnds)
}

func (h *hp) section(value string) (*tok, int, string, bool) {
	n := 1
	for n < len(value) && value[n] >= '0' && value[n] <= '9' {
		n++
	}
	if !starts(value, "*") || n == 1 {
		return nil, 0, value, false
	}
	digits := value[1:n]
	number, err := strconv.Atoi(digits)
	if err != nil || len(digits) > maxParameterDigit {
		number = 1_000_000
	}
	return list("section", term("section-marker", "*"), term("digits", digits)), number, value[n:], true
}

func (h *hp) value(value string) (*tok, string, bool) {
	if value == "" {
		return nil, value, false
	}
	leader, value := h.optCFWS(value)
	if value == "" {
		return nil, value, false
	}
	var t *tok
	if value[0] == '"' {
		t, value = h.quotedString(value)
	} else {
		var ok bool
		if t, value, ok = h.cfwsToken("attribute", "extended-attrtext", value, extAttributeEnds); !ok {
			return nil, value, false
		}
	}
	t.lead(leader)
	return list("value", t), value, true
}

// stripped is Value.stripped_value and Attribute.stripped_value: what a token says, without quotes and comments.
func (t *tok) stripped() string {
	switch t.typ {
	case "value":
		if len(t.kids) == 0 {
			fail("IndexError: list index out of range")
		}
		first := t.kids[0]
		if first.typ == "cfws" && len(t.kids) > 1 {
			first = t.kids[1]
		}
		if first.typ == "quoted-string" || first.typ == "attribute" {
			return first.stripped()
		}
		return t.value()
	case "quoted-string":
		for _, k := range t.kids {
			if k.typ == "bare-quoted-string" {
				return k.value()
			}
		}
	case "attribute":
		for _, k := range t.kids {
			if strings.HasSuffix(k.typ, "attrtext") {
				return k.value()
			}
		}
	}
	return ""
}

// paramValue is Parameter.param_value.
func paramValue(param *tok) string {
	for _, t := range param.kids {
		if t.typ == "value" {
			return t.stripped()
		}
		if t.typ == "quoted-string" {
			for _, bare := range t.kids {
				if bare.typ != "bare-quoted-string" {
					continue
				}
				for _, v := range bare.kids {
					if v.typ == "value" {
						return v.stripped()
					}
				}
			}
		}
	}
	return ""
}

// parameter is get_parameter; false: HeaderParseError.
func (h *hp) parameter(value string) (*tok, string, bool) {
	param := &tok{typ: "parameter", charset: "us-ascii"}
	name, value, ok := h.cfwsToken("attribute", "attrtext", value, attributeEnds)
	if !ok {
		return nil, value, false
	}
	param.add(name)
	if value == "" || value[0] == ';' {
		return param, value, true
	}
	if value[0] == '*' {
		if section, number, rest, ok := h.section(value); ok {
			param.sectioned, param.section = true, number
			param.add(section)
			value = rest
		}
		if value == "" {
			return nil, value, false
		}
		if value[0] == '*' {
			param.add(term("extended-parameter-marker", "*"))
			value = value[1:]
			param.extended = true
		}
	}
	if value == "" {
		fail("IndexError: string index out of range")
	}
	if value[0] != '=' {
		return nil, value, false
	}
	param.add(term("parameter-separator", "="))
	value = value[1:]
	if c, rest := h.optCFWS(value); c != nil {
		param.add(c)
		value = rest
	}
	var remainder *string
	appendTo := param
	// An extended value in quotes, which some mail programs write
	if param.extended && starts(value, `"`) {
		quoted, rest := h.quotedString(value)
		inner := quoted.stripped()
		valid := false
		if param.section == 0 {
			if starts(inner, "'") {
				valid = true
			} else {
				_, after, ok := run("attrtext", inner, attributeEnds)
				if !ok {
					return nil, value, false
				}
				valid = starts(after, "'")
			}
		} else if _, after, ok := run("extended-attrtext", inner, extAttributeEnds); ok {
			valid = after == ""
		}
		if valid {
			remainder = &rest
			param.add(quoted)
			for _, t := range quoted.kids {
				if t.typ == "bare-quoted-string" {
					t.kids = nil
					appendTo = t
					break
				}
			}
			value = inner
		}
	}
	var t *tok
	if !starts(value, "'") {
		if t, value, ok = h.value(value); !ok {
			return nil, value, false
		}
	}
	finish := func() (*tok, string, bool) {
		if remainder != nil {
			if value != "" {
				fail("AssertionError")
			}
			value = *remainder
		}
		return param, value, true
	}
	if (!param.extended || param.section > 0) && !starts(value, "'") {
		if t != nil {
			appendTo.add(t)
		}
		return finish()
	}
	if value == "" {
		appendTo.add(t)
		if remainder == nil {
			return param, value, true
		}
	} else {
		if t != nil {
			charset := t.kids[len(t.kids)-1]
			for _, k := range t.kids {
				if k.typ == "extended-attrtext" {
					charset = k
					break
				}
			}
			appendTo.add(charset)
			param.charset = charset.value()
		}
		if value[0] != '\'' {
			return nil, value, false
		}
		appendTo.add(term("RFC2231-delimiter", "'"))
		value = value[1:]
		if value != "" && value[0] != '\'' {
			language, rest, ok := run("attrtext", value, attributeEnds)
			if !ok {
				return nil, value, false
			}
			appendTo.add(language)
			value = rest
			if !starts(value, "'") {
				return nil, value, false
			}
		}
		appendTo.add(term("RFC2231-delimiter", "'"))
		if value != "" {
			value = value[1:]
		}
	}
	if remainder != nil {
		v := list("value")
		for value != "" {
			switch {
			case in(value[0], wsp):
				t, value = getFWS(value)
			case value[0] == '"':
				t, value = term("DQUOTE", `"`), value[1:]
			default:
				t, value = qcontent(value)
			}
			v.add(t)
		}
		appendTo.add(v)
	} else {
		if t, value, ok = h.value(value); !ok {
			return nil, value, false
		}
		appendTo.add(t)
	}
	return finish()
}

// phrasesTo reads words and specials up to a ";" into t; false: HeaderParseError.
func (h *hp) phrasesTo(t *tok, value string) (string, bool) {
	for value != "" && value[0] != ';' {
		if in(value[0], phraseEnds) {
			t.add(term("misplaced-special", value[:1]))
			value = value[1:]
			continue
		}
		p, rest, ok := h.phrase(value)
		if !ok || len(rest) >= len(value) {
			return value, false
		}
		t.add(p)
		value = rest
	}
	return value, true
}

// parameters is parse_mime_parameters: the tokens of type "parameter" or "invalid-parameter" are the parameters.
func (h *hp) parameters(value string) []*tok {
	var out []*tok
	var last *tok
	for value != "" {
		if param, rest, ok := h.parameter(value); ok {
			out = append(out, param)
			last, value = param, rest
		} else {
			leader, rest := h.optCFWS(value)
			value = rest
			if value == "" {
				return out
			}
			if value[0] != ';' {
				bad := list("invalid-parameter")
				if value, ok = h.phrasesTo(bad, value); !ok {
					fail("HeaderParseError: invalid parameter")
				}
				bad.lead(leader)
				out = append(out, bad)
				last = bad
			}
		}
		if value != "" && value[0] != ';' {
			last.typ = "invalid-parameter"
			junk := list("junk")
			var ok bool
			if value, ok = h.phrasesTo(junk, value); !ok {
				fail("HeaderParseError: invalid parameter")
			}
			last.kids = append(last.kids, junk.kids...)
		}
		if value != "" {
			value = value[1:]
		}
	}
	return out
}

type nameValue struct{ name, value string }

// mimeValues is MimeParameters.params: the sections of RFC 2231 put together.
func mimeValues(params []*tok) []nameValue {
	var order []string
	parts := map[string][]*tok{}
	for _, p := range params {
		if len(p.kids) == 0 || p.kids[0].typ != "attribute" {
			continue
		}
		name := strings.Trim(p.kids[0].value(), pySpace)
		if _, ok := parts[name]; !ok {
			order = append(order, name)
		}
		parts[name] = append(parts[name], p)
	}
	out := make([]nameValue, 0, len(order))
	for _, name := range order {
		sections := parts[name]
		slices.SortStableFunc(sections, func(a, b *tok) int { return a.section - b.section })
		first := sections[0]
		if !first.extended && len(sections) > 1 && sections[1].section == 0 {
			sections = sections[:1]
		}
		var value strings.Builder
		i := 0
		for _, p := range sections {
			if p.section != i && !p.extended {
				continue
			}
			i++
			text := paramValue(p)
			// Python can't turn a value with 8-bit bytes into bytes again: there each %XX stands for itself and the
			// charset is not looked at
			if p.extended && strings.IndexFunc(text, func(r rune) bool { return r >= utf8.RuneSelf }) >= 0 {
				text = percentDecode(text)
			} else if p.extended {
				text = decodeKeep(unquoteToBytes(text), first.charset)
			}
			value.WriteString(text)
		}
		out = append(out, nameValue{name, value.String()})
	}
	return out
}

func unquoteToBytes(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			out = append(out, hexVal(s[i+1])<<4|hexVal(s[i+2]))
			i += 2
			continue
		}
		out = append(out, s[i])
	}
	return out
}

// mimeHeader is a header of a value and parameters, written anew as str(header) writes it.
type mimeHeader struct {
	// head is the value before the parameters, params the parameters as they are written after it
	head, params string
}

func writeParams(params []*tok) string {
	values := mimeValues(params)
	out := make([]string, len(values))
	for i, p := range values {
		out[i] = p.name
		if p.value != "" {
			out[i] += "=" + quoteString(p.value)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return " " + strings.Join(out, "; ")
}

// finishMIME reads the rest of a header whose value so far is out: the parameters after the next ";".
func (h *hp) finishMIME(out *tok, value string) mimeHeader {
	value, ok := h.phrasesTo(out, value)
	if !ok {
		fail("HeaderParseError: invalid header")
	}
	if value == "" {
		return mimeHeader{head: out.str()}
	}
	return mimeHeader{out.str() + ";", writeParams(h.parameters(value[1:]))}
}

func (h *hp) contentType(value string) mimeHeader {
	out := list("content-type")
	if value == "" {
		return mimeHeader{}
	}
	main, rest, ok := h.token(value)
	if !ok {
		return h.finishMIME(out, value)
	}
	out.add(main)
	value = rest
	if !starts(value, "/") {
		return h.finishMIME(out, value)
	}
	out.add(term("content-type-separator", "/"))
	value = value[1:]
	sub, rest, ok := h.token(value)
	if !ok {
		return h.finishMIME(out, value)
	}
	out.add(sub)
	return h.finishMIME(out, rest)
}

func (h *hp) contentDisposition(value string) (string, mimeHeader) {
	out := list("content-disposition")
	if value == "" {
		return "", mimeHeader{}
	}
	t, rest, ok := h.token(value)
	if !ok {
		return "", h.finishMIME(out, value)
	}
	out.add(t)
	return lower(strip(t.value())), h.finishMIME(out, rest)
}

// cte is the header's cte: "7bit" when it names none.
func (h *hp) cte(value string) string {
	out := "7bit"
	if value == "" {
		return out
	}
	if t, rest, ok := h.token(value); ok {
		out, value = lower(strip(t.value())), rest
	}
	junk := list("junk")
	for value != "" {
		if in(value[0], phraseEnds) {
			value = value[1:]
			continue
		}
		p, rest, ok := h.phrase(value)
		if !ok || len(rest) >= len(value) {
			fail("HeaderParseError: invalid Content-Transfer-Encoding")
		}
		junk.add(p)
		value = rest
	}
	return out
}

// count and find are str.count and str.find with a start and an end, which may lie past each other or be -1.
// pyIndex is where Python's slicing takes such a one.
func pyIndex(i, n int) int {
	if i < 0 {
		i += n
	}
	return max(0, min(i, n))
}

func count(s, sub string, start, end int) int {
	start, end = pyIndex(start, len(s)), pyIndex(end, len(s))
	if end <= start {
		return 0
	}
	return strings.Count(s[start:end], sub)
}

func find(s, sub string, start int) int {
	if start > len(s) {
		return -1
	}
	start = pyIndex(start, len(s))
	i := strings.Index(s[start:], sub)
	if i < 0 {
		return -1
	}
	return start + i
}

// param is one parameter as get_param gives it. extended: written after RFC 2231 and still in the header as str()
// writes it (a header with defects keeps its own text), so Python holds it as (charset, language, value).
type param struct {
	name, value       string
	extended, charset bool // charset: the value named one
	encoding          string
}

// collapse is email.utils.collapse_rfc2231_value.
func (v param) collapse() string {
	if !v.extended {
		return unquote(v.value)
	}
	charset := v.encoding
	if !v.charset {
		charset = "us-ascii"
	}
	var raw []byte
	for _, r := range v.value {
		switch {
		case r < 0x100:
			raw = append(raw, byte(r))
		case r < 0x10000:
			raw = fmt.Appendf(raw, `\u%04x`, r)
		default:
			raw = fmt.Appendf(raw, `\U%08x`, r)
		}
	}
	if text, ok := decode(raw, charset, false); ok {
		return text
	}
	return unquote(v.value)
}

// headerParams is Message._get_params_preserve with decode_params, each value unquoted as get_param does.
func headerParams(header string) []param {
	s := ";" + header
	var out []nameValue
	start, steps := 0, 0
	for find(s, ";", start) == start {
		start++
		end := find(s, ";", start)
		ind, diff := start, 0
		for end > 0 {
			diff += count(s, `"`, ind, end) - count(s, `\"`, ind, end)
			if diff%2 == 0 {
				break
			}
			end, ind = ind, find(s, ";", end+1)
			// Python's loop can be made to run long by a header of nothing but quotes and ";"
			if steps++; steps > 10*len(s) {
				fail("ValueError: parameters can't be read")
			}
		}
		if end < 0 {
			end = len(s)
		}
		// Python slices: an end before the start gives nothing
		piece := s[start:max(start, end)]
		name, value, found := strings.Cut(piece, "=")
		if found {
			name, value = lower(strings.TrimRight(name, pySpace)), strings.TrimLeft(value, pySpace)
			piece = name + "=" + value
		}
		name, value, _ = strings.Cut(strip(piece), "=")
		value = strip(value)
		out = append(out, nameValue{strip(name), value})
		start = end
		if start < 0 {
			break
		}
	}
	return decodeParams(out)
}

// decodeParams is email.utils.decode_params and get_param's unquoting of what it returns.
func decodeParams(raw []nameValue) []param {
	if len(raw) == 0 {
		return nil
	}
	out := []param{{name: raw[0].name, value: unquote(raw[0].value)}}
	type segment struct {
		number, value     string
		numbered, encoded bool
	}
	var names []string
	continued := map[string][]segment{}
	for _, v := range raw[1:] {
		value := unquote(v.value)
		m := continuation.FindStringSubmatch(v.name)
		if m == nil {
			out = append(out, param{name: v.name, value: unquote(`"` + quote(value) + `"`)})
			continue
		}
		if _, seen := continued[m[1]]; !seen {
			names = append(names, m[1])
		}
		// Numbers as text without leading zeros: the shorter is the smaller, however long they are
		continued[m[1]] = append(continued[m[1]], segment{strings.TrimLeft(m[3], "0"), value, m[3] != "", strings.HasSuffix(v.name, "*")})
	}
	for _, name := range names {
		segments := continued[name]
		// A part without a number counts as 0, and is left out where there is a 0
		if slices.ContainsFunc(segments, func(s segment) bool { return s.numbered && s.number == "" }) {
			segments = slices.DeleteFunc(segments, func(s segment) bool { return !s.numbered })
		}
		slices.SortStableFunc(segments, func(a, b segment) int {
			return cmp.Or(cmp.Compare(len(a.number), len(b.number)), strings.Compare(a.number, b.number))
		})
		var joined strings.Builder
		extended := false
		for _, s := range segments {
			if s.encoded {
				s.value, extended = percentDecode(s.value), true
			}
			joined.WriteString(s.value)
		}
		v := param{name: name, value: quote(joined.String()), extended: extended}
		if extended {
			if parts := strings.SplitN(v.value, "'", 3); len(parts) == 3 {
				v.charset, v.encoding, v.value = true, parts[0], parts[2]
			}
		}
		v.value = unquote(`"` + v.value + `"`)
		out = append(out, v)
	}
	return out
}

var continuation = regexp.MustCompile(`^([0-9A-Za-z_]+)\*(([0-9]+)\*?)?$`)

// percentDecode is urllib.parse.unquote with Latin-1: each %XX is the sign of that number.
func percentDecode(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			out.WriteRune(rune(hexVal(s[i+1])<<4 | hexVal(s[i+2])))
			i += 2
		} else {
			out.WriteByte(s[i])
		}
	}
	return out.String()
}

// unquote is email.utils.unquote.
func unquote(s string) string {
	if len(s) > 1 {
		if s[0] == '"' && s[len(s)-1] == '"' {
			return strings.ReplaceAll(strings.ReplaceAll(s[1:len(s)-1], `\\`, `\`), `\"`, `"`)
		}
		if s[0] == '<' && s[len(s)-1] == '>' {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// quote is email.utils.quote.
func quote(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) }
