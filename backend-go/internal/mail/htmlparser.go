package mail

// Python 3.15's html.parser.HTMLParser (convert_charrefs, no scripting), fed a whole page and closed, and html.unescape.

import (
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

// HTMLAttr is a tag's attribute, its name in lower case; Value is "" for one without a value.
type HTMLAttr struct{ Name, Value string }

// HTMLHandler is what a page is told to. Start gets the attributes only when Attributes is set.
type HTMLHandler struct {
	Start      func(tag string, attrs []HTMLAttr)
	End        func(tag string)
	Data       func(text string)
	Attributes bool
}

const htmlSpace = "\t\n\r\f "

type htmlParser struct {
	raw string
	h   HTMLHandler
	// cdata is the element whose content is read as it is; escapable says that its character references count
	cdata     string
	escapable bool
}

// ParseHTML reads a page.
func ParseHTML(page string, h HTMLHandler) {
	p := &htmlParser{raw: page, h: h, escapable: true}
	p.goAhead(false)
	p.goAhead(true)
}

func (p *htmlParser) data(text string) {
	if p.h.Data != nil && text != "" {
		p.h.Data(text)
	}
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// opens says whether s starts with prefix and a letter.
func opens(s, prefix string) bool {
	return strings.HasPrefix(s, prefix) && len(s) > len(prefix) && isLetter(s[len(prefix)])
}

// endOfRaw is where the end tag of the raw element starts, from i on; -1 for none.
func (p *htmlParser) endOfRaw(i int) int {
	if p.cdata == "plaintext" {
		return len(p.raw)
	}
	for {
		j := strings.Index(p.raw[i:], "</")
		if j < 0 {
			return -1
		}
		i += j
		end := i + 2 + len(p.cdata)
		if end < len(p.raw) && asciiEqualFold(p.raw[i+2:end], p.cdata) && in(p.raw[end], htmlSpace+"/>") {
			return i
		}
		i += 2
	}
}

func asciiEqualFold(s, lowerCase string) bool {
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerCase[i] {
			return false
		}
	}
	return true
}

func (p *htmlParser) goAhead(end bool) {
	i, n := 0, len(p.raw)
	for i < n {
		var j int
		if p.cdata == "" {
			if j = strings.IndexByte(p.raw[i:], '<'); j >= 0 {
				j += i
			} else {
				// A character reference may be cut off: wait for what follows, as Python does
				from := n
				for count := 0; count < 34 && from > i; count++ {
					_, size := utf8.DecodeLastRuneInString(p.raw[:from])
					from -= size
				}
				if amp := strings.LastIndexByte(p.raw[from:], '&'); amp >= 0 && !strings.ContainsAny(p.raw[from+amp:], htmlSpace+";") {
					break
				}
				j = n
			}
		} else if j = p.endOfRaw(i); j < 0 {
			break
		}
		if i < j {
			p.text(p.raw[i:j])
		}
		if i = j; i == n {
			break
		}
		rest := p.raw[i:]
		var k int
		switch {
		case opens(rest, "<"):
			k = p.startTag(i)
		case strings.HasPrefix(rest, "</"):
			k = p.endTag(i)
		case strings.HasPrefix(rest, "<!--"):
			k = p.comment(i)
		case strings.HasPrefix(rest, "<?"):
			k = p.upTo(i+2, ">")
		case strings.HasPrefix(rest, "<!"):
			k = p.declaration(i)
		case i+1 < n || end:
			p.data("<")
			k = i + 1
		default:
			k = -2
		}
		if k == -2 {
			break
		}
		if k < 0 {
			if !end {
				break
			}
			// What is left unfinished is left out
			if rest == "</" {
				p.data("</")
			}
			k = n
		}
		i = k
	}
	if end && i < n {
		p.text(p.raw[i:n])
		i = n
	}
	p.raw = p.raw[i:]
}

func (p *htmlParser) text(text string) {
	if p.escapable {
		text = unescape(text)
	}
	p.data(text)
}

// upTo is the position after the next mark from i on, -1 for none.
func (p *htmlParser) upTo(i int, mark string) int {
	if i <= len(p.raw) {
		if j := strings.Index(p.raw[i:], mark); j >= 0 {
			return i + j + len(mark)
		}
	}
	return -1
}

func (p *htmlParser) comment(i int) int {
	body := p.raw[i+4:]
	// An empty one is closed by the first ">" or "->"
	if strings.HasPrefix(body, ">") {
		return i + 5
	}
	if strings.HasPrefix(body, "->") {
		return i + 6
	}
	for j := 0; ; {
		dashes := strings.Index(body[j:], "--")
		if dashes < 0 {
			return -1
		}
		j += dashes
		if strings.HasPrefix(body[j+2:], ">") {
			return i + 4 + j + 3
		}
		if strings.HasPrefix(body[j+2:], "!>") {
			return i + 4 + j + 4
		}
		j++
	}
}

func (p *htmlParser) declaration(i int) int {
	rest := p.raw[i:]
	switch {
	case strings.HasPrefix(rest, "<![CDATA["):
		return p.upTo(i+9, "]]>")
	case len(rest) >= 9 && asciiEqualFold(rest[:9], "<!doctype"):
		return p.upTo(i+9, ">")
	}
	return p.upTo(i+2, ">")
}

// skip is where, from i on, the first byte is that is in set (within: false) or is not (within: true).
func skip(s string, i int, set string, within bool) int {
	for i < len(s) && in(s[i], set) == within {
		i++
	}
	return i
}

// attribute matches attrfind_tolerant at k, which locatetagend matches too: a name after a blank, "/" or quote, a value
// if one follows. ok is false for none; value is as written, has says whether there is one.
func attribute(s string, k int) (name, value string, has bool, end int, ok bool) {
	if k >= len(s) || k == 0 || !in(s[k-1], htmlSpace+`'"/`) || in(s[k], htmlSpace+"/>") {
		return "", "", false, k, false
	}
	end = skip(s, k+1, htmlSpace+"/=>", false)
	name = s[k:end]
	j := skip(s, end, htmlSpace, true)
	if j >= len(s) || s[j] != '=' {
		return name, "", false, end, true
	}
	j = skip(s, j+1, htmlSpace, true)
	if j < len(s) && (s[j] == '\'' || s[j] == '"') {
		closing := strings.IndexByte(s[j+1:], s[j])
		if closing < 0 {
			return name, "", false, end, true
		}
		return name, s[j : j+closing+2], true, j + closing + 2, true
	}
	end = skip(s, j, ">"+htmlSpace, false)
	return name, s[j:end], true, end, true
}

// tagEnd matches locatetagend at i and returns the position after its ">", -1 if the tag doesn't end.
func (p *htmlParser) tagEnd(i int) int {
	j := skip(p.raw, i+1, htmlSpace+"/>", false)
	j = skip(p.raw, j, htmlSpace+"/", true)
	for {
		_, _, _, end, ok := attribute(p.raw, j)
		if !ok {
			break
		}
		j = skip(p.raw, end, htmlSpace+"/", true)
	}
	if j >= len(p.raw) || p.raw[j] != '>' {
		return -1
	}
	return j + 1
}

// tagSpace matches (?:[\t\n\r\f ]|/(?!>))* at k.
func tagSpace(s string, k int) int {
	for k < len(s) && (in(s[k], htmlSpace) || s[k] == '/' && !(k+1 < len(s) && s[k+1] == '>')) {
		k++
	}
	return k
}

// lowerName is str.lower(), quickly for the usual names, which are ASCII.
func lowerName(s string) string {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return pytext.Lower(s)
		}
	}
	return strings.ToLower(s)
}

// tagName reads tagfind_tolerant at i: the name in lower case, and where what follows it begins.
func (p *htmlParser) tagName(i int) (string, int) {
	end := skip(p.raw, i+1, htmlSpace+"/>", false)
	return lowerName(p.raw[i:end]), tagSpace(p.raw, end)
}

func (p *htmlParser) startTag(i int) int {
	endpos := p.tagEnd(i + 1)
	if endpos < 0 {
		return -1
	}
	tag, k := p.tagName(i + 1)
	var attrs []HTMLAttr
	for k < endpos {
		name, value, has, end, ok := attribute(p.raw, k)
		if !ok {
			break
		}
		if p.h.Attributes {
			if has && len(value) > 0 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] {
				value = value[1:max(1, len(value)-1)]
			}
			if value != "" {
				value = unescapeAttr(value)
			}
			attrs = append(attrs, HTMLAttr{lowerName(name), value})
		}
		k = tagSpace(p.raw, end)
	}
	last := ""
	if k < endpos {
		last = pytext.Strip(p.raw[k:endpos])
	}
	if last != ">" && last != "/>" {
		p.data(p.raw[i:endpos])
		return endpos
	}
	if p.h.Start != nil {
		p.h.Start(tag, attrs)
	}
	if last == "/>" {
		if p.h.End != nil {
			p.h.End(tag)
		}
		return endpos
	}
	switch tag {
	case "script", "style", "xmp", "iframe", "noembed", "noframes", "plaintext":
		p.cdata, p.escapable = tag, false
	case "textarea", "title":
		p.cdata, p.escapable = tag, true
	}
	return endpos
}

func (p *htmlParser) endTag(i int) int {
	if strings.IndexByte(p.raw[i+2:], '>') < 0 {
		return -1
	}
	if !opens(p.raw[i:], "</") {
		if p.raw[i+2] == '>' {
			return i + 3
		}
		return p.upTo(i+2, ">")
	}
	j := p.tagEnd(i + 2)
	if j < 0 {
		return -1
	}
	tag, _ := p.tagName(i + 2)
	if p.h.End != nil {
		p.h.End(tag)
	}
	p.cdata, p.escapable = "", true
	return j
}

var (
	attrCharRef = regexp.MustCompile(`&(#[0-9]+|#[xX][0-9a-fA-F]+|[a-zA-Z][a-zA-Z0-9]*)[;=]?`)
)

// The numbers HTML reads as other characters, or as none
var invalidCharRefs = map[int64]string{
	0x00: "\ufffd", 0x0d: "\r", 0x80: "\u20ac", 0x81: "\x81", 0x82: "\u201a", 0x83: "\u0192", 0x84: "\u201e",
	0x85: "\u2026", 0x86: "\u2020", 0x87: "\u2021", 0x88: "\u02c6", 0x89: "\u2030", 0x8a: "\u0160", 0x8b: "\u2039",
	0x8c: "\u0152", 0x8d: "\x8d", 0x8e: "\u017d", 0x8f: "\x8f", 0x90: "\x90", 0x91: "\u2018", 0x92: "\u2019",
	0x93: "\u201c", 0x94: "\u201d", 0x95: "\u2022", 0x96: "\u2013", 0x97: "\u2014", 0x98: "\u02dc", 0x99: "\u2122",
	0x9a: "\u0161", 0x9b: "\u203a", 0x9c: "\u0153", 0x9d: "\x9d", 0x9e: "\u017e", 0x9f: "\u0178",
}

func invalidCodepoint(n int64) bool {
	return n >= 0x1 && n <= 0x8 || n >= 0xe && n <= 0x1f || n >= 0x7f && n <= 0x9f || n >= 0xfdd0 && n <= 0xfdef ||
		n == 0xb || n&0xfffe == 0xfffe
}

// Go's UnescapeString leaves a name whose characters take more bytes than its reference
var longer = map[string]string{"nGt;": "\u226b\u20d2", "nLt;": "\u226a\u20d2"}

// named is the character a known reference stands for.
func named(name string) string {
	if text, ok := longer[name]; ok {
		return text
	}
	return html.UnescapeString("&" + name)
}

// known says whether name, with its ";" if it has one, is a character reference.
func known(name string) bool {
	if !strings.HasSuffix(name, ";") {
		return legacyEntities[name]
	}
	// Go reads the start of an unknown one as a legacy name, which leaves its ";" standing
	text := named(name)
	return text != "&"+name && (name == "semi;" || !strings.HasSuffix(text, ";"))
}

func replaceCharRef(ref string) string {
	s := ref[1:]
	if s[0] == '#' {
		digits, base := strings.TrimSuffix(s[1:], ";"), 10
		if digits != "" && (digits[0] == 'x' || digits[0] == 'X') {
			digits, base = digits[1:], 16
		}
		n, err := strconv.ParseInt(digits, base, 64)
		if err != nil {
			n = 1 << 40
		}
		if text, ok := invalidCharRefs[n]; ok {
			return text
		}
		if n >= 0xd800 && n <= 0xdfff || n > 0x10ffff {
			return "\ufffd"
		}
		if invalidCodepoint(n) {
			return ""
		}
		return string(rune(n))
	}
	if known(s) {
		return named(s)
	}
	// The longest name it starts with, of two characters or more
	for x := len(s); x > 0; {
		_, size := utf8.DecodeLastRuneInString(s[:x])
		x -= size
		if utf8.RuneCountInString(s[:x]) < 2 {
			break
		}
		if known(s[:x]) {
			return named(s[:x]) + s[x:]
		}
	}
	return ref
}

// unescape is html.unescape.
func unescape(s string) string {
	// By hand what html's _charref matches: "&", then "#" and digits, "#x" and hex digits, or a name of up to 32
	// characters; then a ";" if one is there
	var out strings.Builder
	done := 0
	for i := 0; ; {
		amp := strings.IndexByte(s[i:], '&')
		if amp < 0 {
			break
		}
		i += amp
		end := refEnd(s, i+1)
		if end < 0 {
			i++
			continue
		}
		out.WriteString(s[done:i])
		out.WriteString(replaceCharRef(s[i:end]))
		i, done = end, end
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// refEnd is where the reference that starts at i, after its "&", ends; -1 for none.
func refEnd(s string, i int) int {
	end := i
	if end < len(s) && s[end] == '#' {
		digits := "0123456789"
		if end++; end < len(s) && (s[end] == 'x' || s[end] == 'X') {
			digits, end = "0123456789abcdefABCDEF", end+1
		}
		first := end
		if end = skip(s, end, digits, true); end == first {
			return -1
		}
	} else {
		for count := 0; count < 32 && end < len(s) && !in(s[end], "\t\n\f <&#;"); count++ {
			_, size := utf8.DecodeRuneInString(s[end:])
			end += size
		}
		if end == i {
			return -1
		}
	}
	if end < len(s) && s[end] == ';' {
		end++
	}
	return end
}

// unescapeAttr is _unescape_attrvalue: in a value, a name counts only if it is all of one and no "=" follows.
func unescapeAttr(s string) string {
	return attrCharRef.ReplaceAllStringFunc(s, func(ref string) string {
		if strings.HasPrefix(ref, "&#") || !strings.HasSuffix(ref, "=") && known(ref[1:]) {
			return unescape(ref)
		}
		return ref
	})
}
