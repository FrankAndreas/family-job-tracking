package pagetitle

import (
	"strings"

	"golang.org/x/net/html"

	"github.com/frankandreas/family-job-tracking/backend-go/internal/pytext"
)

// ExtractTitle is the page's og:title, else its <title>; white space collapsed, at most 200 characters; nil for none.
// The page is read as Python's HTMLParser reads one that is not closed: a title without its end is none.
func ExtractTitle(page string) *string {
	tokens := html.NewTokenizer(strings.NewReader(page))
	var ogTitle, title string
	inTitle, titleDone := false, false
	at := 0 // where the next token starts
	for {
		kind := tokens.Next()
		if kind == html.ErrorToken {
			break
		}
		at += len(tokens.Raw())
		switch kind {
		case html.StartTagToken, html.SelfClosingTagToken:
			tag, more := tokens.TagName()
			name := string(tag)
			values := map[string]string{}
			for more {
				var key, value []byte
				key, value, more = tokens.TagAttr()
				values[string(key)] = string(value)
			}
			// Python reads a noscript's content, and what follows <x/>, as tags
			if name == "noscript" || kind == html.SelfClosingTagToken {
				tokens.NextIsNotRawText()
			}
			property := values["property"]
			if property == "" {
				property = values["name"]
			}
			switch {
			case name == "meta" && pytext.Lower(property) == "og:title" && values["content"] != "" && ogTitle == "":
				ogTitle = values["content"]
			case name == "title" && !titleDone:
				inTitle = kind == html.StartTagToken
				titleDone = !inTitle
			case name == "script" && kind == html.StartTagToken:
				// Python ends a script at its first end tag, HTML (and x/net) may not after a "<!--" in it
				end := endTag(page[at:], "</script")
				if end >= 0 && strings.Contains(page[at:at+end], "<!--") {
					at += end
					tokens = html.NewTokenizer(strings.NewReader(page[at:]))
				}
			}
		case html.EndTagToken:
			if tag, _ := tokens.TagName(); string(tag) == "title" && inTitle {
				inTitle, titleDone = false, true
			}
		case html.TextToken:
			if inTitle && endTag(page[at:], "</title") == 0 {
				title += string(tokens.Text())
			}
		}
	}
	if ogTitle != "" {
		title = ogTitle
	}
	title = pytext.Cut(strings.Join(strings.FieldsFunc(title, pytext.IsSpace), " "), maxTitle)
	if title == "" {
		return nil
	}
	return &title
}

// endTag is where rest has the end tag ("</title"), -1 for nowhere.
func endTag(rest, end string) int {
	for from := 0; ; {
		i := strings.IndexByte(rest[from:], '<')
		if i < 0 {
			return -1
		}
		from += i
		after := from + len(end)
		if after >= len(rest) {
			return -1
		}
		if strings.EqualFold(rest[from:after], end) && strings.IndexByte("\t\n\r\f />", rest[after]) >= 0 {
			return from
		}
		from++
	}
}
