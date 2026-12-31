// Package mail reads a mail as Python's email package does with policy.default: the feed parser's parts, the headers as
// _header_value_parser reads them, transfer encodings and charsets, get_body and iter_attachments, and HTML as
// html.parser reads it. Headers are read when they are asked for. A broken mail gives what Python makes of it; what
// Python fails on, and what is larger or deeper than what is read here, is an *Error (see Catch) — never a result with
// something left out.
//
// Begun from the budget's backend-go, c6e67bc.
package mail

import (
	"bytes"
	"slices"
	"strings"

	"github.com/frankandreas/family-job-tracking/backend/internal/pytext"
)

// The limits of what is read; far beyond what mails have.
const (
	maxDepth       = 100      // parts in parts
	maxParts       = 500      // parts of a mail
	maxLines       = 20_000   // header lines of a mail
	maxHeader      = 64 << 10 // one header that is looked into
	maxHeaderTotal = 1 << 20  // all headers that are looked into
)

type header struct{ name, value string }

// budget is what a mail may still cost.
type budget struct{ parts, lines, headerBytes int }

// Part is one MIME entity: a mail, or a part of one (email.message.EmailMessage).
type Part struct {
	headers  []header
	budget   *budget
	children []*Part
	// list says the payload is a list of parts (is_multipart), not text
	list bool
	// payload is the body of a part that isn't made of parts
	payload     []byte
	defaultType string
	// start and end are where its body begins and where the part ends
	start, end int

	kind, disposed *string
	params         map[string][]param
}

// parser is email.feedparser over the whole mail: lines end at CR LF, LF or CR.
type parser struct {
	raw    []byte
	copied bool
	pos    int
	// ends are the delimiters that end the part being read, the innermost last; "" stands for an empty line
	ends []string
	// last is the part made most recently, whose text loses the line end before a delimiter
	last   *Part
	budget budget
}

// Parse reads a mail.
func Parse(raw []byte) *Part {
	p := &parser{raw: raw, budget: budget{parts: maxParts, lines: maxLines, headerBytes: maxHeaderTotal}}
	return p.part("text/plain", 0)
}

// isDelimiter is feedparser's boundarymatch: the delimiter, "--" when it closes, blanks and the line end.
func isDelimiter(line []byte, separator string) (match, closing bool) {
	if len(line) < len(separator) || string(line[:len(separator)]) != separator {
		return false, false
	}
	rest := line[len(separator):]
	rest, closing = bytes.CutPrefix(rest, []byte("--"))
	rest = bytes.TrimLeft(rest, " \t")
	switch string(rest) {
	case "", "\n", "\r", "\r\n":
		return true, closing
	}
	return false, false
}

// peek is the next line, "" at the end of the mail or of the part.
func (p *parser) peek() []byte {
	if p.pos >= len(p.raw) {
		return nil
	}
	line, _ := nextLine(p.raw[p.pos:])
	for i := len(p.ends) - 1; i >= 0; i-- {
		if p.ends[i] == "" {
			if line[0] == '\r' || line[0] == '\n' {
				return nil
			}
		} else if match, _ := isDelimiter(line, p.ends[i]); match {
			return nil
		}
	}
	return line
}

func (p *parser) next() []byte {
	line := p.peek()
	p.pos += len(line)
	return line
}

// rest reads all that is left of the part.
func (p *parser) rest() []byte {
	start := p.pos
	for len(p.next()) > 0 {
	}
	return p.raw[start:p.pos]
}

// nextLine splits after the first line end: CR LF, LF or a CR alone (Python's universal newlines).
func nextLine(b []byte) (line, rest []byte) {
	for i, c := range b {
		switch c {
		case '\n':
			return b[:i+1], b[i+1:]
		case '\r':
			if i+1 < len(b) && b[i+1] == '\n' {
				i++
			}
			return b[:i+1], b[i+1:]
		}
	}
	return b, nil
}

// headerName is what comes before the colon of a header line: printable ASCII without blanks.
func headerName(name []byte) bool {
	return !slices.ContainsFunc(name, func(c byte) bool { return c < 0x21 || c > 0x7e })
}

func (p *parser) readHeaders(part *Part) {
	// Folded lines are collected and joined once: a header of many short lines costs no more than one long line
	var folded []string
	name := ""
	finish := func() {
		if name != "" {
			// header_source_parse and header_fetch_parse: the line ends are gone, the leading blanks too
			part.headers = append(part.headers, header{name, strings.TrimLeft(strings.Join(folded, ""), " \t")})
		}
		name, folded = "", folded[:0]
	}
	for first := true; ; first = false {
		line := p.peek()
		if len(line) == 0 {
			break
		}
		text := bytes.TrimRight(line, "\r\n")
		colon := bytes.IndexByte(text, ':')
		from := bytes.HasPrefix(text, []byte("From "))
		continued := len(text) > 0 && (text[0] == ' ' || text[0] == '\t')
		if !from && !continued && (colon < 0 || !headerName(text[:colon])) {
			// Not a header: the body starts here, after an empty line
			if len(text) == 0 {
				p.pos += len(line)
			}
			break
		}
		if p.budget.lines--; p.budget.lines < 0 {
			limit("more than %d header lines", maxLines)
		}
		before := p.pos
		p.pos += len(line)
		switch {
		case continued:
			// Before the first header, and after a line that is left out, it continues nothing and is left out too
			if name != "" {
				folded = append(folded, string(text))
			}
			continue
		case from:
			finish()
			// A mailbox's envelope line is no header; the last of the block is the body's first line
			if next := p.peek(); !first && !isHeaderLine(next) {
				p.pos = before
				if len(next) > 0 && (next[0] == '\r' || next[0] == '\n') {
					p.dropEmptyLine(len(line), len(next))
				}
				return
			}
			continue
		}
		finish()
		// A line without a name is left out
		if colon > 0 {
			name = string(text[:colon])
			folded = append(folded, string(text[colon+1:]))
		}
	}
	finish()
}

// isHeaderLine is feedparser's headerRE: a mailbox's "From " line, a name with its colon, or a continued line.
func isHeaderLine(line []byte) bool {
	if len(line) == 0 {
		return false
	}
	colon := bytes.IndexByte(line, ':')
	return line[0] == ' ' || line[0] == '\t' || bytes.HasPrefix(line, []byte("From ")) || colon >= 0 && headerName(line[:colon])
}

// dropEmptyLine takes away the empty line that stands after the line read next: the two change places, in a copy of
// the mail, and reading goes on after the empty line. Everything else stays where it is.
func (p *parser) dropEmptyLine(line, empty int) {
	if !p.copied {
		p.raw, p.copied = bytes.Clone(p.raw), true
	}
	moved := bytes.Clone(p.raw[p.pos : p.pos+line])
	copy(p.raw[p.pos:], p.raw[p.pos+line:p.pos+line+empty])
	copy(p.raw[p.pos+empty:], moved)
	p.pos += empty
}

// part reads a message or a part of one, up to the delimiter that ends it.
func (p *parser) part(defaultType string, depth int) *Part {
	if p.budget.parts--; p.budget.parts < 0 {
		limit("more than %d parts", maxParts)
	}
	if depth > maxDepth {
		limit("parts nested deeper than %d", maxDepth)
	}
	part := &Part{budget: &p.budget, defaultType: defaultType}
	p.last = part
	p.readHeaders(part)
	part.start = p.pos
	defer func() { part.end = p.pos }()
	kind := part.ContentType()
	maintype, _, _ := strings.Cut(kind, "/")
	switch {
	case kind == "message/delivery-status":
		// Blocks of headers, an empty line between them
		part.list = true
		for {
			p.ends = append(p.ends, "")
			part.children = append(part.children, p.part("text/plain", depth+1))
			p.ends = p.ends[:len(p.ends)-1]
			p.next()
			if len(p.peek()) == 0 {
				return part
			}
		}
	case maintype == "message":
		part.list = true
		part.children = []*Part{p.part("text/plain", depth+1)}
	case maintype == "multipart":
		p.multipart(part, kind, depth)
	default:
		part.payload = p.rest()
	}
	return part
}

func (p *parser) multipart(part *Part, kind string, depth int) {
	named, ok := part.param("Content-Type", "boundary")
	if !ok {
		part.payload = p.rest()
		return
	}
	boundary := strings.TrimRightFunc(named.collapse(), pytext.IsSpace)
	// Read for its error alone, as the feed parser does
	part.transferEncoding()
	separator := "--" + boundary
	inside := "text/plain"
	if kind == "multipart/digest" {
		inside = "message/rfc822"
	}
	preamble := p.pos
	for {
		line := p.next()
		if len(line) == 0 {
			break
		}
		match, closing := isDelimiter(line, separator)
		if !match {
			continue
		}
		if closing {
			// The epilogue is left out
			if !part.list {
				part.payload = p.raw[preamble : p.pos-len(line)]
			}
			p.rest()
			return
		}
		part.list = true
		// More delimiter lines make no parts
		for {
			next := p.peek()
			if match, _ := isDelimiter(next, separator); !match {
				break
			}
			p.pos += len(next)
		}
		p.ends = append(p.ends, separator)
		child := p.part(inside, depth+1)
		// The line end before a delimiter belongs to it
		if last := p.last; !strings.HasPrefix(last.ContentType(), "multipart/") && !last.list {
			last.payload = trimEOL(last.payload)
		}
		p.ends = p.ends[:len(p.ends)-1]
		part.children = append(part.children, child)
		p.last = part
	}
	if !part.list {
		part.payload = p.raw[preamble:p.pos]
	}
}

func trimEOL(b []byte) []byte {
	if rest, ok := bytes.CutSuffix(b, []byte("\n")); ok {
		return bytes.TrimSuffix(rest, []byte("\r"))
	}
	return bytes.TrimSuffix(b, []byte("\r"))
}

// get is a header's first value as it stands, unfolded.
func (p *Part) get(name string) (string, bool) {
	for _, h := range p.headers {
		if strings.EqualFold(h.name, name) {
			return h.value, true
		}
	}
	return "", false
}

// Raw is a header's first value as it stands, unfolded but not decoded; "" for none.
func (p *Part) Raw(name string) string {
	value, _ := p.get(name)
	return value
}

// look counts what is about to be read of a header.
func (p *Part) look(value string) {
	p.budget.headerBytes -= len(value)
	if len(value) > maxHeader || p.budget.headerBytes < 0 {
		limit("header too long")
	}
}

// Text is str() of an unstructured header, encoded words decoded; false for none.
func (p *Part) Text(name string) (string, bool) {
	value, ok := p.get(name)
	if !ok {
		return "", false
	}
	p.look(value)
	return ReplaceInvalid([]byte((&hp{}).unstructured(value).str())), true
}

// Texts are str() of all unstructured headers of this name.
func (p *Part) Texts(name string) []string {
	var out []string
	for _, h := range p.headers {
		if strings.EqualFold(h.name, name) {
			p.look(h.value)
			out = append(out, ReplaceInvalid([]byte((&hp{}).unstructured(h.value).str())))
		}
	}
	return out
}

// AddressText is str() of the first address header of this name, as msg[name] reads it; false for none.
func (p *Part) AddressText(name string) (string, bool) {
	value, ok := p.get(name)
	if !ok {
		return "", false
	}
	p.look(value)
	return (&hp{}).addressText(value), true
}

// AddressTexts are str() of all address headers of this name (From, To, Cc).
func (p *Part) AddressTexts(name string) []string {
	var out []string
	for _, h := range p.headers {
		if strings.EqualFold(h.name, name) {
			p.look(h.value)
			out = append(out, (&hp{}).addressText(h.value))
		}
	}
	return out
}

// MessageID is str() of the Message-ID header, "" for none.
func (p *Part) MessageID() string {
	value, ok := p.get("Message-ID")
	if !ok {
		return ""
	}
	p.look(value)
	return ReplaceInvalid([]byte((&hp{}).messageID(value).str()))
}

// Date is the Date header as it stands, "" for none.
func (p *Part) Date() string {
	value, _ := p.get("Date")
	p.look(value)
	return ReplaceInvalid([]byte(value))
}

// mime reads a Content-Type or Content-Disposition header and keeps its parameters.
func (p *Part) mime(name string) []param {
	if p.params == nil {
		p.params = map[string][]param{}
	}
	if params, ok := p.params[name]; ok {
		return params
	}
	value, ok := p.get(name)
	var params []param
	if ok {
		p.look(value)
		h := &hp{}
		var header mimeHeader
		if name == "Content-Type" {
			header = h.contentType(value)
		} else {
			_, header = h.contentDisposition(value)
		}
		params = headerParams(ReplaceInvalid([]byte(header.head + header.params)))
	}
	p.params[name] = params
	return params
}

// param is get_param of a header: the first parameter of this name; false for none.
func (p *Part) param(headerName, name string) (param, bool) {
	for _, v := range p.mime(headerName) {
		if strings.EqualFold(v.name, name) {
			return v, true
		}
	}
	return param{}, false
}

// ContentType is get_content_type: "maintype/subtype" in lower case.
func (p *Part) ContentType() string {
	if p.kind != nil {
		return *p.kind
	}
	kind := p.defaultType
	if _, ok := p.get("Content-Type"); ok {
		value, _ := p.get("Content-Type")
		p.look(value)
		header := (&hp{}).contentType(value)
		// _splitparam: the header as str() writes it, up to its first ";"
		head, _, _ := strings.Cut(ReplaceInvalid([]byte(header.head+header.params)), ";")
		kind = lower(strip(head))
		if strings.Count(kind, "/") != 1 {
			kind = "text/plain"
		}
	}
	p.kind = &kind
	return kind
}

// disposition is the Content-Disposition's value in lower case, "" for none.
func (p *Part) disposition() string {
	if p.disposed != nil {
		return *p.disposed
	}
	disposition := ""
	if value, ok := p.get("Content-Disposition"); ok {
		p.look(value)
		disposition, _ = (&hp{}).contentDisposition(value)
	}
	p.disposed = &disposition
	return disposition
}

// Attached is is_attachment.
func (p *Part) Attached() bool { return p.disposition() == "attachment" }

// Filename is get_filename: the disposition's, else the type's "name"; "" for none, and for an empty one.
func (p *Part) Filename() string {
	name, ok := p.param("Content-Disposition", "filename")
	if !ok {
		name, ok = p.param("Content-Type", "name")
	}
	if !ok {
		return ""
	}
	return strip(name.collapse())
}

func (p *Part) transferEncoding() string {
	value, ok := p.get("Content-Transfer-Encoding")
	if !ok {
		return "7bit"
	}
	p.look(value)
	return (&hp{}).cte(value)
}

// Payload is get_payload(decode=True): the body with its transfer encoding undone; of a part made of parts, nil.
func (p *Part) Payload() []byte {
	if p.list {
		return nil
	}
	switch p.transferEncoding() {
	case "base64":
		return decodeB(joinLines(p.payload))
	case "quoted-printable":
		return decodeQP(p.payload)
	case "x-uuencode", "uuencode", "uue", "x-uue":
		return decodeUU(p.payload)
	}
	return p.payload
}

// Content is get_content of a text part: its charset, ASCII without one. An unknown charset fails.
func (p *Part) Content() string {
	charset := "ascii"
	if v, ok := p.param("Content-Type", "charset"); ok {
		if v.extended {
			// get_text_content hands the three parts to decode() as they are
			fail("TypeError: decode() argument 'encoding' must be str, not tuple")
		}
		charset = v.value
	}
	payload := p.Payload()
	// bytes.decode looks no charset up for nothing
	if len(payload) == 0 {
		return ""
	}
	if strings.IndexByte(charset, 0) >= 0 {
		fail("ValueError: embedded null character")
	}
	text, ok := decode(payload, charset, false)
	if !ok {
		fail("LookupError: unknown encoding: %.100s", charset)
	}
	return text
}

// Original are the bytes of the message inside an attached mail, as they arrived; raw is the mail that was parsed, and
// p one of the parts of a multipart, whose last line end belongs to the delimiter. A part that runs to the end of a
// cut-off mail has no delimiter after it.
func (p *Part) Original(raw []byte) []byte {
	if p.end == len(raw) {
		return raw[p.start:]
	}
	return trimEOL(raw[p.start:p.end])
}

func (p *Part) subtype() (string, string) {
	maintype, sub, _ := strings.Cut(p.ContentType(), "/")
	return maintype, sub
}

// startPart is the child a multipart/related's "start" names, -1 for none.
func (p *Part) startPart() (string, int) {
	v, _ := p.param("Content-Type", "start")
	start := v.value
	// Written after RFC 2231 it equals no Content-ID
	if v.extended || start == "" {
		return "", -1
	}
	return start, slices.IndexFunc(p.children, func(c *Part) bool {
		id, ok := c.Text("Content-ID")
		return ok && id == start
	})
}

// Body is get_body(preferencelist=(subtype,)): the first text part of this kind that is the mail's text, not an
// attachment; of a multipart/related only its start part is looked into. nil for none.
func (p *Part) Body(subtype string) *Part {
	if p.Attached() {
		return nil
	}
	maintype, sub := p.subtype()
	if maintype == "text" {
		if sub == subtype {
			return p
		}
		return nil
	}
	if maintype != "multipart" || !p.list {
		return nil
	}
	children := p.children
	if sub == "related" && len(children) > 0 {
		_, i := p.startPart()
		children = children[max(i, 0) : max(i, 0)+1]
	}
	for _, child := range children {
		if found := child.Body(subtype); found != nil {
			return found
		}
	}
	return nil
}

// branches says whether the part is made of parts, in which files can be.
func (p *Part) branches() bool {
	maintype, _ := p.subtype()
	return maintype == "multipart" && p.list && len(p.children) > 0
}

// holds says whether q is p or a part in it.
func (p *Part) holds(q *Part) bool {
	return q != nil && (p == q || slices.ContainsFunc(p.children, func(c *Part) bool { return c.holds(q) }))
}

// Attachments are the files of the mail, at any depth. Of a mail whose files are all at its top it is Python's
// iter_attachments, which looks no deeper: files inside a formatted text (Apple Mail) or a signed mail are here, too.
func (p *Part) Attachments() []*Part {
	f := finder{shown: [2]*Part{p.Body("plain"), p.Body("html")}}
	maintype, sub := p.subtype()
	switch {
	case !p.branches():
		// The mail is nothing but a file, as from a scanner
		if maintype != "multipart" && maintype != "message" && (maintype != "text" || p.Attached()) && len(p.payload) > 0 {
			f.found = []*Part{p}
		}
	case sub == "alternative":
		f.text(p, new(f.shows(p)))
	case sub == "related":
		_, start := p.startPart()
		for i, c := range p.children {
			if i != max(start, 0) || c.branches() {
				f.beside(c)
			}
		}
	default:
		seen := map[string]bool{}
		for _, c := range p.children {
			kind := c.ContentType()
			if (kind == "text/plain" || kind == "text/html") && !c.Attached() && !seen[kind] {
				seen[kind] = true
				continue
			}
			f.beside(c)
		}
	}
	return f.found
}

// finder collects the files of a mail.
type finder struct {
	// shown are the parts the mail's text is taken from
	shown [2]*Part
	found []*Part
}

func (f *finder) shows(p *Part) bool { return p.holds(f.shown[0]) || p.holds(f.shown[1]) }

// beside takes a part that stands for itself: a file, or a multipart with files in it.
func (f *finder) beside(p *Part) {
	_, sub := p.subtype()
	switch {
	case !p.branches():
		if p != f.shown[0] && p != f.shown[1] {
			f.found = append(f.found, p)
		}
	case sub == "alternative" || sub == "related":
		f.text(p, new(f.shows(p)))
	default:
		for _, c := range p.children {
			f.beside(c)
		}
	}
}

// text takes a part of a formatted text, which comes in several forms and with pictures of its own (a logo in the
// signature): only what is a file of its own counts. done: the text is shown already; else its first form is kept as a
// file, so that it isn't lost.
func (f *finder) text(p *Part, done *bool) {
	maintype, sub := p.subtype()
	if p.branches() {
		for _, c := range p.children {
			if sub == "related" && !c.branches() {
				kind, _ := c.subtype()
				if _, ok := c.Text("Content-ID"); ok && kind == "image" {
					continue
				}
			}
			f.text(c, done)
		}
		return
	}
	if maintype == "text" && !p.Attached() && (p.Filename() == "" || sub == "calendar") {
		if *done || sub != "plain" && sub != "html" {
			return
		}
		*done = true
	}
	f.found = append(f.found, p)
}

// strip and lower are str.strip() and str.lower().
func strip(s string) string { return pytext.Strip(s) }

func lower(s string) string { return pytext.Lower(s) }

func splitSpace(s string) []string { return strings.FieldsFunc(s, pytext.IsSpace) }
