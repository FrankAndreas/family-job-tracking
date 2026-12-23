// Package pyurl is what the app uses of Python's urllib.parse (3.14): urlsplit, hostname and port, parse_qsl and
// urljoin. Links are compared and fetched by these rules, and Go's net/url differs in many places.
package pyurl

import (
	"errors"
	"math"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

// Parts is a split link. The Has fields tell a part that is there and empty from one that isn't, as urljoin does.
type Parts struct {
	Scheme, Netloc, Path, Query, Fragment string
	HasNetloc, HasQuery, HasFragment      bool
}

// ErrInvalid is the ValueError of a link that can't be split.
var ErrInvalid = errors.New("pyurl: invalid link")

// C0 controls and the space, which are stripped from a link's start
const controlOrSpace = "\x00\x01\x02\x03\x04\x05\x06\x07\x08\t\n\x0b\x0c\r\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17" +
	"\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f "

var unsafe = strings.NewReplacer("\t", "", "\r", "", "\n", "")

func isAlpha(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func isScheme(s string) bool {
	for i := range len(s) {
		if c := s[i]; !isAlpha(c) && !(c >= '0' && c <= '9') && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

// Split is urlsplit.
func Split(url string) (p Parts, err error) {
	url = unsafe.Replace(strings.TrimLeft(url, controlOrSpace))
	if i := strings.IndexByte(url, ':'); i > 0 && isAlpha(url[0]) && isScheme(url[:i]) {
		p.Scheme, url = strings.ToLower(url[:i]), url[i+1:]
	}
	if strings.HasPrefix(url, "//") {
		end := len(url)
		if i := strings.IndexAny(url[2:], "/?#"); i >= 0 {
			end = i + 2
		}
		p.Netloc, p.HasNetloc, url = url[2:end], true, url[end:]
		open, closed := strings.Contains(p.Netloc, "["), strings.Contains(p.Netloc, "]")
		if open != closed || open && !bracketedNetloc(p.Netloc) {
			return Parts{}, ErrInvalid
		}
	}
	url, p.Fragment, p.HasFragment = strings.Cut(url, "#")
	p.Path, p.Query, p.HasQuery = strings.Cut(url, "?")
	if !netlocUnderNFKC(p.Netloc) {
		return Parts{}, ErrInvalid
	}
	return p, nil
}

var ipvFuture = regexp.MustCompile(`^v[a-fA-F0-9]+\.[^\n]+$`)

func bracketedNetloc(netloc string) bool {
	hostAndPort := netloc[strings.LastIndexByte(netloc, '@')+1:]
	before, bracketed, open := strings.Cut(hostAndPort, "[")
	var host string
	if open {
		var port string
		host, port, _ = strings.Cut(bracketed, "]")
		if before != "" || port != "" && !strings.HasPrefix(port, ":") {
			return false
		}
	} else {
		host, _, _ = strings.Cut(hostAndPort, ":")
	}
	if strings.HasPrefix(host, "v") {
		return ipvFuture.MatchString(host)
	}
	address, err := netip.ParseAddr(host)
	return err == nil && !address.Is4()
}

// netlocUnderNFKC: no character of the netloc becomes a delimiter when it is normalized (_checknetloc).
func netlocUnderNFKC(netloc string) bool {
	n := strings.NewReplacer("@", "", ":", "", "#", "", "?", "").Replace(netloc)
	normalized := norm.NFKC.String(n)
	return normalized == n || !strings.ContainsAny(normalized, "/?#@:")
}

func (p Parts) hostinfo() (host, port string) {
	info := p.Netloc[strings.LastIndexByte(p.Netloc, '@')+1:]
	if _, bracketed, open := strings.Cut(info, "["); open {
		host, port, _ = strings.Cut(bracketed, "]")
		_, port, _ = strings.Cut(port, ":")
		return host, port
	}
	host, port, _ = strings.Cut(info, ":")
	return host, port
}

// Hostname is the host in lower case, without brackets; "" for none. A zone keeps its case.
func (p Parts) Hostname() string {
	host, _ := p.hostinfo()
	host, zone, percent := strings.Cut(host, "%")
	if percent {
		zone = "%" + zone
	}
	return pytext.Lower(host) + zone
}

// Port is the port, ok false where none is written; an error for one that is no number up to 65535.
func (p Parts) Port() (port int, ok bool, err error) {
	_, text := p.hostinfo()
	if text == "" {
		return 0, false, nil
	}
	n, err := strconv.ParseUint(text, 10, 64)
	if errors.Is(err, strconv.ErrRange) {
		n, err = math.MaxUint64, nil
	}
	if err != nil || n > 65535 {
		return 0, false, ErrInvalid
	}
	return int(n), true, nil
}

// Unsplit is urlunsplit of parts as they were split: of an empty query or fragment the "?" or "#" stays only where Has
// says so.
func (p Parts) Unsplit() string {
	url := p.Path
	if p.HasNetloc {
		if url != "" && !strings.HasPrefix(url, "/") {
			url = "/" + url
		}
		url = "//" + p.Netloc + url
	} else if strings.HasPrefix(url, "//") {
		url = "//" + url
	}
	if p.Scheme != "" {
		url = p.Scheme + ":" + url
	}
	if p.HasQuery {
		url += "?" + p.Query
	}
	if p.HasFragment {
		url += "#" + p.Fragment
	}
	return url
}

// Join is urljoin for a base that is an http or https link: where its redirect to location leads.
func Join(base, location string) (string, error) {
	if location == "" {
		return base, nil
	}
	b, err := Split(base)
	if err != nil {
		return "", err
	}
	l, err := Split(location)
	if err != nil {
		return "", err
	}
	if l.Scheme != "" && l.Scheme != b.Scheme {
		return location, nil
	}
	l.Scheme = b.Scheme
	if l.Netloc != "" {
		return l.Unsplit(), nil
	}
	l.Netloc, l.HasNetloc = b.Netloc, b.HasNetloc
	if l.Path == "" {
		l.Path = b.Path
		if !l.HasQuery {
			l.Query, l.HasQuery = b.Query, b.HasQuery
			if !l.HasFragment {
				l.Fragment, l.HasFragment = b.Fragment, b.HasFragment
			}
		}
		return l.Unsplit(), nil
	}
	baseParts := strings.Split(b.Path, "/")
	if baseParts[len(baseParts)-1] != "" {
		// The last one is no folder
		baseParts = baseParts[:len(baseParts)-1]
	}
	segments := strings.Split(l.Path, "/")
	if !strings.HasPrefix(l.Path, "/") {
		all := append(baseParts, segments...)
		// Empty ones in the middle would double slashes
		segments = all[:1:1]
		for i := 1; i < len(all)-1; i++ {
			if all[i] != "" {
				segments = append(segments, all[i])
			}
		}
		if len(all) > 1 {
			segments = append(segments, all[len(all)-1])
		}
	}
	var resolved []string
	for _, segment := range segments {
		switch segment {
		case "..":
			if len(resolved) > 0 {
				resolved = resolved[:len(resolved)-1]
			}
		case ".":
		default:
			resolved = append(resolved, segment)
		}
	}
	if last := segments[len(segments)-1]; last == "." || last == ".." {
		resolved = append(resolved, "")
	}
	if l.Path = strings.Join(resolved, "/"); l.Path == "" {
		l.Path = "/"
	}
	return l.Unsplit(), nil
}

// Pair is a name and value of a query.
type Pair struct{ Name, Value string }

// ParseQSL is parse_qsl with keep_blank_values: split at "&" only, "+" is a space, and a "%" that starts no "%xx"
// stays.
func ParseQSL(query string) []Pair {
	var pairs []Pair
	for _, field := range strings.Split(query, "&") {
		if field == "" {
			continue
		}
		name, value, _ := strings.Cut(field, "=")
		pairs = append(pairs, Pair{unquotePlus(name), unquotePlus(value)})
	}
	return pairs
}

// unquotePlus is unquote_plus: each run of ASCII characters is unquoted to bytes, which are read as UTF-8.
func unquotePlus(s string) string {
	var out strings.Builder
	var run []byte
	flush := func() {
		out.WriteString(DecodeUTF8(run))
		run = run[:0]
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= utf8.RuneSelf:
			flush()
			r, size := utf8.DecodeRuneInString(s[i:])
			out.WriteRune(r)
			i += size - 1
			continue
		case c == '+':
			c = ' '
		case c == '%' && i+2 < len(s):
			if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				c, i = byte(n), i+2
			}
		}
		run = append(run, c)
	}
	flush()
	return out.String()
}

// DecodeUTF8 is bytes.decode("utf-8", errors="replace"): one U+FFFD for each longest start of a character that doesn't
// go on, where Go puts one for every byte or one for a whole run.
func DecodeUTF8(b []byte) string {
	var out strings.Builder
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r != utf8.RuneError || size > 1 {
			out.Write(b[:size])
			b = b[size:]
			continue
		}
		// How far it is a character's start: what one more continuation byte or two would complete
		n := 1
		for n < len(b) && n < utf8.UTFMax && startsRune(b[:n+1]) {
			n++
		}
		out.WriteRune(utf8.RuneError)
		b = b[n:]
	}
	return out.String()
}

// startsRune: b, which is no whole character, could still become one.
func startsRune(b []byte) bool { return !utf8.FullRune(b) }
