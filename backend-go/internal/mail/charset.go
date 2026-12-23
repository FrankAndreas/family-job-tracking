package mail

// Charsets by Python's names for them, decoded as bytes.decode does with errors="replace" (a text) or
// "surrogateescape" (a header: the bytes that are no text stay, and become U+FFFD when the header is put together).

import (
	"encoding/binary"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
)

// The charsets of more than one byte a character. Of broken bytes Go and Python make different texts.
var multiByte = map[string]encoding.Encoding{
	"gbk": simplifiedchinese.GBK, "gb2312": simplifiedchinese.GBK, "gb18030": simplifiedchinese.GB18030,
	"big5": traditionalchinese.Big5, "shift_jis": japanese.ShiftJIS, "cp932": japanese.ShiftJIS,
	"euc_jp": japanese.EUCJP, "euc_kr": korean.EUCKR, "cp949": korean.EUCKR, "iso2022_jp": japanese.ISO2022JP,
}

// lookup is codecs.lookup: the codec a charset's name stands for.
func lookup(name string) (string, bool) {
	// encodings.normalize_encoding, after codecs' own lower-casing
	var sb strings.Builder
	gap := false
	for _, c := range name {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' {
			if gap && sb.Len() > 0 {
				sb.WriteByte('_')
			}
			sb.WriteRune(c)
			gap = false
		} else {
			gap = true
		}
	}
	norm := sb.String()
	if codec, ok := codecNames[norm]; ok {
		return codec, true
	}
	codec, ok := codecNames[strings.ReplaceAll(norm, ".", "_")]
	// Only an alias may be written with a "." for a "_"
	return codec, ok && (!strings.Contains(norm, ".") || codec != strings.ReplaceAll(norm, ".", "_"))
}

// decode reads b in the charset; keep leaves the bytes that are none of its text as they are. false: Python knows no
// such charset, or it is one that isn't read here.
func decode(b []byte, charset string, keep bool) (string, bool) {
	codec, ok := lookup(charset)
	if !ok {
		return "", false
	}
	bad := func(out *strings.Builder, raw byte) {
		if keep {
			out.WriteByte(raw)
		} else {
			out.WriteRune(utf8.RuneError)
		}
	}
	var out strings.Builder
	switch codec {
	case "ascii":
		for _, c := range b {
			if c < 0x80 {
				out.WriteByte(c)
			} else {
				bad(&out, c)
			}
		}
		return out.String(), true
	case "utf_8", "utf_8_sig":
		if codec == "utf_8_sig" {
			b = []byte(strings.TrimPrefix(string(b), "\ufeff"))
		}
		if keep {
			return string(b), true
		}
		return replaceInvalid(b), true
	case "utf_16", "utf_16_le", "utf_16_be":
		return decodeUTF16(b, codec), true
	case "utf_32", "utf_32_le", "utf_32_be":
		return decodeUTF32(b, codec), true
	}
	if table, ok := singleByte[codec]; ok {
		upper := []rune(table)
		for _, c := range b {
			switch {
			case c < 0x80:
				out.WriteByte(c)
			case upper[c-0x80] == utf8.RuneError:
				bad(&out, c)
			default:
				out.WriteRune(upper[c-0x80])
			}
		}
		return out.String(), true
	}
	e, ok := multiByte[codec]
	if !ok {
		return "", false
	}
	text, err := e.NewDecoder().Bytes(b)
	if err != nil {
		return "", false
	}
	return string(text), true
}

// decodeKeep is a header's bytes in a charset; of an unknown one they stay as they are.
func decodeKeep(b []byte, charset string) string {
	if text, ok := decode(b, charset, true); ok {
		return text
	}
	return string(b)
}

func decodeUTF16(b []byte, codec string) string {
	var order binary.ByteOrder = binary.LittleEndian
	if codec == "utf_16_be" {
		order = binary.BigEndian
	}
	if codec == "utf_16" && len(b) >= 2 {
		switch {
		case b[0] == 0xfe && b[1] == 0xff:
			order, b = binary.BigEndian, b[2:]
		case b[0] == 0xff && b[1] == 0xfe:
			b = b[2:]
		}
	}
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = order.Uint16(b[2*i:])
	}
	out := string(utf16.Decode(units))
	if len(b)%2 != 0 {
		out += string(utf8.RuneError)
	}
	return out
}

func decodeUTF32(b []byte, codec string) string {
	var order binary.ByteOrder = binary.LittleEndian
	if codec == "utf_32_be" {
		order = binary.BigEndian
	}
	if codec == "utf_32" && len(b) >= 4 {
		switch {
		case binary.BigEndian.Uint32(b) == 0xfeff:
			order, b = binary.BigEndian, b[4:]
		case binary.LittleEndian.Uint32(b) == 0xfeff:
			b = b[4:]
		}
	}
	var out strings.Builder
	for ; len(b) >= 4; b = b[4:] {
		out.WriteRune(rune(order.Uint32(b)))
	}
	if len(b) > 0 {
		out.WriteRune(utf8.RuneError)
	}
	return out.String()
}

// replaceInvalid is Python's errors="replace" for UTF-8: one U+FFFD for each longest start of a character that is
// broken off, and one for every other wrong byte.
func replaceInvalid(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size != 1 {
			sb.WriteRune(r)
			i += size
			continue
		}
		sb.WriteRune(utf8.RuneError)
		i += brokenStart(b[i:])
	}
	return sb.String()
}

// brokenStart is how many bytes at the start of b could begin a character (b begins with none that is whole).
func brokenStart(b []byte) int {
	first, low, high, length := b[0], byte(0x80), byte(0xbf), 0
	switch {
	case first >= 0xc2 && first <= 0xdf:
		length = 2
	case first >= 0xe0 && first <= 0xef:
		length = 3
		if first == 0xe0 {
			low = 0xa0
		} else if first == 0xed {
			high = 0x9f
		}
	case first >= 0xf0 && first <= 0xf4:
		length = 4
		if first == 0xf0 {
			low = 0x90
		} else if first == 0xf4 {
			high = 0x8f
		}
	}
	n := 1
	for n < length && n < len(b) && b[n] >= low && b[n] <= high {
		n, low, high = n+1, 0x80, 0xbf
	}
	return n
}
