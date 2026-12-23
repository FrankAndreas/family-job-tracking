package mail

// The transfer encodings: get_payload(decode=True), and encoded words.

import (
	"bytes"
	"encoding/base64"
	"strings"
)

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func hexVal(c byte) byte {
	switch {
	case c >= 'a':
		return c - 'a' + 10
	case c >= 'A':
		return c - 'A' + 10
	}
	return c - '0'
}

// decodeWord is _encoded_words.decode of "=?" + word + "?=".
func decodeWord(word string) (string, bool) {
	parts := strings.Split(word, "?")
	if len(parts) != 3 {
		return "", false
	}
	charset, _, _ := strings.Cut(parts[0], "*")
	var raw []byte
	switch parts[1] {
	case "q", "Q":
		data := strings.ReplaceAll(parts[2], "_", " ")
		raw = unquoteHex(data, '=')
	case "b", "B":
		raw = decodeB([]byte(parts[2]))
	default:
		return "", false
	}
	return decodeKeep(raw, charset), true
}

func unquoteHex(s string, mark byte) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == mark && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			out = append(out, hexVal(s[i+1])<<4|hexVal(s[i+2]))
			i += 2
			continue
		}
		out = append(out, s[i])
	}
	return out
}

// a2b is binascii.a2b_base64 without strict mode: what isn't base64 is skipped, "=" wherever it stands, and the padding
// only counts after the last group. false: the data ends in the middle of a group.
func a2b(data []byte) ([]byte, bool) {
	clean := make([]byte, 0, len(data))
	pads := 0
	for _, c := range data {
		switch {
		case c == '=':
			pads++
		case c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/':
			clean = append(clean, c)
			pads = 0
		}
	}
	if rest := len(clean) % 4; rest == 1 || rest > 1 && rest+pads < 4 {
		return nil, false
	}
	return raw64(clean), true
}

func raw64(clean []byte) []byte {
	out := make([]byte, base64.RawStdEncoding.DecodedLen(len(clean)))
	n, _ := base64.RawStdEncoding.Decode(out, clean)
	return out[:n]
}

// decodeB is _encoded_words.decode_b: data whose padding is missing is padded; what can't be decoded stays as it is.
func decodeB(encoded []byte) []byte {
	missing := ""
	if n := len(encoded) % 4; n != 0 {
		missing = "==="[:4-n]
	}
	padded := encoded
	if missing != "" {
		padded = append(bytes.Clone(encoded), missing...)
	}
	// base64.b64decode(validate=True): only the alphabet, padded as it should be
	if bytes.IndexByte(padded, '\r') < 0 && bytes.IndexByte(padded, '\n') < 0 {
		out := make([]byte, base64.StdEncoding.DecodedLen(len(padded)))
		if n, err := base64.StdEncoding.Decode(out, padded); err == nil {
			return out[:n]
		}
	}
	if out, ok := a2b(encoded); ok {
		return out
	}
	if out, ok := a2b(append(bytes.Clone(encoded), "=="...)); ok {
		return out
	}
	return encoded
}

// decodeQP is binascii.a2b_qp, which Python reads quoted-printable with.
func decodeQP(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		if b[i] != '=' {
			out = append(out, b[i])
			i++
			continue
		}
		i++
		if i >= len(b) {
			break
		}
		switch {
		case b[i] == '\n' || b[i] == '\r': // a soft line break: the rest of the line is left out
			for i < len(b) && b[i] != '\n' {
				i++
			}
			i++
		case b[i] == '=': // as broken writers meant it: one "="
			out = append(out, '=')
			i++
		case i+1 < len(b) && isHex(b[i]) && isHex(b[i+1]):
			out = append(out, hexVal(b[i])<<4|hexVal(b[i+1]))
			i += 2
		default:
			out = append(out, '=')
		}
	}
	return out
}

// uuSlack is how much more than its own length a uuencoded body may decode to.
const uuSlack = 64 << 10

// decodeUU is message._decode_uu; a broken one stays as it is. One that decodes to much more than it has itself is
// over a limit: a line of one character can stand for 63 bytes. A real attachment shrinks, but for lines whose blanks
// at the end were stripped on the way, which the slack is for.
func decodeUU(encoded []byte) []byte {
	// Line by line, not collected first: a mail of very short lines would need hundreds of MB for that
	next := func(rest []byte) (line, after []byte) {
		line, after = nextLine(rest)
		return bytes.TrimRight(line, "\r\n"), after
	}
	rest := encoded
	for begun := false; !begun; {
		if len(rest) == 0 {
			return encoded
		}
		var line []byte
		line, rest = next(rest)
		if after, ok := bytes.CutPrefix(line, []byte("begin ")); ok {
			mode, _, _ := bytes.Cut(after, []byte(" "))
			begun = len(mode) > 0 && len(bytes.Trim(mode, "01234567")) == 0
		}
	}
	out := []byte{}
	for len(rest) > 0 {
		var line []byte
		line, rest = next(rest)
		if len(line) == 0 {
			return encoded
		}
		if string(bytes.Trim(line, " \t\r\n\f")) == "end" {
			break
		}
		decoded, ok := a2bUU(line)
		if !ok {
			// Some encoders pad the line with more than belongs to it
			decoded, ok = a2bUU(line[:min(len(line), ((int(line[0]-32)&63)*4+5)/3)])
		}
		if !ok {
			return encoded
		}
		if len(out)+len(decoded) > len(encoded)+uuSlack {
			limit("uuencoded data grows when decoded")
		}
		out = append(out, decoded...)
	}
	return out
}

// a2bUU is binascii.a2b_uu of one line; false where that fails.
func a2bUU(line []byte) ([]byte, bool) {
	if len(line) == 0 {
		return nil, false
	}
	n := int(line[0]-' ') & 63
	line = line[1:]
	decoded := make([]byte, 0, n)
	var bits, have int
	for len(decoded) < n {
		// Past the end of the line, and at a line end, stand zeros
		var six byte
		if len(line) > 0 {
			if c := line[0]; c != '\n' && c != '\r' {
				if c < ' ' || c > ' '+64 {
					return nil, false
				}
				six = (c - ' ') & 63
			}
			line = line[1:]
		}
		bits, have = (bits<<6|int(six))&0xffff, have+6
		if have >= 8 {
			have -= 8
			decoded = append(decoded, byte(bits>>have))
		}
	}
	return decoded, len(bytes.Trim(line, " `\r\n")) == 0
}

// joinLines is b"".join(b.splitlines()).
func joinLines(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if c != '\r' && c != '\n' {
			out = append(out, c)
		}
	}
	return out
}
