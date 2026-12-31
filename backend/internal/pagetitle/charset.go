package pagetitle

import (
	"bytes"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/encoding/unicode/utf32"

	"github.com/frankandreas/family-job-tracking/backend/internal/pytext"
	"github.com/frankandreas/family-job-tracking/backend/internal/pyurl"
)

// headBytes is how far into a page its own charset is looked for; browsers look at the first 1024 bytes.
const headBytes = 4096

// charsetOf is the charset a page is read in: the one its Content-Type names, else the one the page itself names, else
// utf-8.
func charsetOf(contentType string, page []byte) string {
	if named := namedCharset(contentType); named != "" {
		return named
	}
	page = page[:min(len(page), headBytes)]
	switch {
	case bytes.HasPrefix(page, []byte("\xef\xbb\xbf")):
		return "utf-8"
	case bytes.HasPrefix(page, []byte("\xff\xfe")), bytes.HasPrefix(page, []byte("\xfe\xff")):
		return "utf-16"
	}
	switch name := codecName(metaCharset(page)); {
	case name == "latin_1" || name == "ascii":
		// What browsers take them for: the quotes and dashes of Windows are in it
		return "cp1252"
	case name == "" || strings.HasPrefix(name, "utf_16") || strings.HasPrefix(name, "utf_32"):
		// The tag was read a byte a letter, so it can't be true
		return "utf-8"
	default:
		return name
	}
}

// metaCharset is what the first <meta charset="..."> or <meta http-equiv="Content-Type" content="..."> names, "" for
// none.
func metaCharset(page []byte) string {
	tokens := html.NewTokenizer(bytes.NewReader(page))
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return ""
		case html.StartTagToken, html.SelfClosingTagToken:
			tag, more := tokens.TagName()
			if string(tag) != "meta" {
				continue
			}
			values := map[string]string{}
			for more {
				var key, value []byte
				key, value, more = tokens.TagAttr()
				values[string(key)] = string(value)
			}
			if named := pytext.Strip(values["charset"]); named != "" {
				return named
			}
			if strings.EqualFold(pytext.Strip(values["http-equiv"]), "content-type") {
				if named := namedCharset(values["content"]); named != "" {
					return named
				}
			}
		}
	}
}

// namedCharset is the charset a Content-Type names, "" for none (_charset).
func namedCharset(contentType string) string {
	params := strings.Split(contentType, ";")
	for _, param := range params[1:] {
		key, value, _ := strings.Cut(param, "=")
		if value = pytext.Strip(value); value != "" && pytext.Lower(pytext.Strip(key)) == "charset" {
			return strings.Trim(value, `"`)
		}
	}
	return ""
}

// codecs are Python's text codecs that pages use, by their module's name; the others count as unknown.
var codecs = map[string]encoding.Encoding{
	"latin_1":      charmap.ISO8859_1,
	"iso8859_2":    charmap.ISO8859_2,
	"iso8859_3":    charmap.ISO8859_3,
	"iso8859_4":    charmap.ISO8859_4,
	"iso8859_5":    charmap.ISO8859_5,
	"iso8859_6":    charmap.ISO8859_6,
	"iso8859_7":    charmap.ISO8859_7,
	"iso8859_8":    charmap.ISO8859_8,
	"iso8859_9":    charmap.ISO8859_9,
	"iso8859_10":   charmap.ISO8859_10,
	"iso8859_13":   charmap.ISO8859_13,
	"iso8859_14":   charmap.ISO8859_14,
	"iso8859_15":   charmap.ISO8859_15,
	"iso8859_16":   charmap.ISO8859_16,
	"cp437":        charmap.CodePage437,
	"cp850":        charmap.CodePage850,
	"cp852":        charmap.CodePage852,
	"cp855":        charmap.CodePage855,
	"cp858":        charmap.CodePage858,
	"cp860":        charmap.CodePage860,
	"cp862":        charmap.CodePage862,
	"cp863":        charmap.CodePage863,
	"cp865":        charmap.CodePage865,
	"cp866":        charmap.CodePage866,
	"cp874":        charmap.Windows874,
	"cp1250":       charmap.Windows1250,
	"cp1251":       charmap.Windows1251,
	"cp1252":       charmap.Windows1252,
	"cp1253":       charmap.Windows1253,
	"cp1254":       charmap.Windows1254,
	"cp1255":       charmap.Windows1255,
	"cp1256":       charmap.Windows1256,
	"cp1257":       charmap.Windows1257,
	"cp1258":       charmap.Windows1258,
	"koi8_r":       charmap.KOI8R,
	"koi8_u":       charmap.KOI8U,
	"mac_roman":    charmap.Macintosh,
	"mac_cyrillic": charmap.MacintoshCyrillic,
	"utf_16":       unicode.UTF16(unicode.LittleEndian, unicode.UseBOM),
	"utf_16_le":    unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM),
	"utf_16_be":    unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM),
	"utf_32":       utf32.UTF32(utf32.LittleEndian, utf32.UseBOM),
	"gbk":          simplifiedchinese.GBK,
	"gb2312":       simplifiedchinese.GBK,
	"gb18030":      simplifiedchinese.GB18030,
	"big5":         traditionalchinese.Big5,
	"shift_jis":    japanese.ShiftJIS,
	"cp932":        japanese.ShiftJIS,
	"euc_jp":       japanese.EUCJP,
	"iso2022_jp":   japanese.ISO2022JP,
	"euc_kr":       korean.EUCKR,
	"cp949":        korean.EUCKR,
}

// spellings are the other names Python knows the codecs by (encodings.aliases).
var spellings = map[string]string{
	"ascii":        "646 ansi_x3.4_1968 ansi_x3.4_1986 ansi_x3_4_1968 cp367 csascii ibm367 iso646_us iso_646.irv_1991 iso_ir_6 us us_ascii",
	"latin_1":      "8859 cp819 csisolatin1 ibm819 iso8859 iso8859_1 iso_8859_1 iso_8859_1_1987 iso_ir_100 l1 latin latin1",
	"iso8859_2":    "csisolatin2 iso_8859_2 iso_8859_2_1987 iso_ir_101 l2 latin2",
	"iso8859_3":    "csisolatin3 iso_8859_3 iso_8859_3_1988 iso_ir_109 l3 latin3",
	"iso8859_4":    "csisolatin4 iso_8859_4 iso_8859_4_1988 iso_ir_110 l4 latin4",
	"iso8859_5":    "csisolatincyrillic cyrillic iso_8859_5 iso_8859_5_1988 iso_ir_144",
	"iso8859_6":    "arabic asmo_708 csisolatinarabic ecma_114 iso_8859_6 iso_8859_6_1987 iso_ir_127",
	"iso8859_7":    "csisolatingreek ecma_118 elot_928 greek greek8 iso_8859_7 iso_8859_7_1987 iso_ir_126",
	"iso8859_8":    "csisolatinhebrew hebrew iso_8859_8 iso_8859_8_1988 iso_8859_8_e iso_8859_8_i iso_ir_138",
	"iso8859_9":    "csisolatin5 iso_8859_9 iso_8859_9_1989 iso_ir_148 l5 latin5",
	"iso8859_10":   "csisolatin6 iso_8859_10 iso_8859_10_1992 iso_ir_157 l6 latin6",
	"iso8859_13":   "iso_8859_13 l7 latin7",
	"iso8859_14":   "iso_8859_14 iso_8859_14_1998 iso_celtic iso_ir_199 l8 latin8",
	"iso8859_15":   "iso_8859_15 l9 latin9",
	"iso8859_16":   "iso_8859_16 iso_8859_16_2001 iso_ir_226 l10 latin10",
	"cp437":        "437 cspc8codepage437 ibm437",
	"cp850":        "850 cspc850multilingual ibm850",
	"cp852":        "852 cspcp852 ibm852",
	"cp855":        "855 csibm855 ibm855",
	"cp858":        "858 csibm858 ibm858",
	"cp860":        "860 csibm860 ibm860",
	"cp862":        "862 cspc862latinhebrew ibm862",
	"cp863":        "863 csibm863 ibm863",
	"cp865":        "865 csibm865 ibm865",
	"cp866":        "866 csibm866 ibm866",
	"cp874":        "874 ms874 windows_874",
	"cp1250":       "1250 windows_1250",
	"cp1251":       "1251 windows_1251",
	"cp1252":       "1252 windows_1252",
	"cp1253":       "1253 windows_1253",
	"cp1254":       "1254 windows_1254",
	"cp1255":       "1255 windows_1255",
	"cp1256":       "1256 windows_1256",
	"cp1257":       "1257 windows_1257",
	"cp1258":       "1258 windows_1258",
	"koi8_r":       "cskoi8r",
	"koi8_u":       "",
	"mac_roman":    "macintosh macroman",
	"mac_cyrillic": "maccyrillic",
	"utf_8":        "cp65001 u8 utf utf8 utf8_ucs2 utf8_ucs4",
	"utf_8_sig":    "",
	"utf_16":       "u16 utf16",
	"utf_16_le":    "unicodelittleunmarked utf_16le",
	"utf_16_be":    "unicodebigunmarked utf_16be",
	"utf_32":       "u32 utf32",
	"gbk":          "936 cp936 ms936",
	"gb2312":       "chinese csiso58gb231280 euc_cn euccn eucgb2312_cn gb2312_1980 gb2312_80 iso_ir_58 x_mac_simp_chinese",
	"gb18030":      "gb18030_2000",
	"big5":         "big5_tw csbig5 x_mac_trad_chinese",
	"shift_jis":    "csshiftjis s_jis shiftjis sjis x_mac_japanese",
	"cp932":        "932 ms932 ms_kanji mskanji windows_31j",
	"euc_jp":       "eucjp u_jis ujis",
	"iso2022_jp":   "csiso2022jp iso2022jp iso_2022_jp",
	"euc_kr":       "cseuckr euckr korean ks_c_5601 ks_c_5601_1987 ks_x_1001 ksc5601 ksx1001 x_mac_korean",
	"cp949":        "949 ms949 uhc",
}

var aliases = func() map[string]string {
	found := map[string]string{}
	for codec, names := range spellings {
		for _, name := range strings.Fields(names) {
			found[name] = codec
		}
	}
	return found
}()

// codecName is the module's name of a charset, as Python's codecs.lookup finds it.
func codecName(charset string) string {
	// encodings.normalize_encoding: letters, digits and dots, any run of other characters one "_"
	var out strings.Builder
	gap := false
	for _, r := range charset {
		if r == '.' || r >= '0' && r <= '9' || r|0x20 >= 'a' && r|0x20 <= 'z' {
			if gap && out.Len() > 0 {
				out.WriteByte('_')
			}
			out.WriteRune(r)
			gap = false
		} else {
			gap = true
		}
	}
	name := strings.ToLower(out.String())
	if codec, ok := aliases[name]; ok {
		return codec
	}
	if codec, ok := aliases[strings.ReplaceAll(name, ".", "_")]; ok {
		return codec
	}
	return name
}

// Where Python's table differs from x/text's: the other ISO 8859 ones have the C1 controls in 0x80..0x9F, too.
var pythons = map[string]map[byte]rune{"cp1255": {0xca: '\uFFFD'}, "koi8_u": {0xae: '\u255D', 0xbe: '\u256C'}}

func decodeTable(table *charmap.Charmap, name string, body []byte) string {
	var out strings.Builder
	for _, c := range body {
		r, differs := pythons[name][c]
		switch {
		case differs:
		case c >= 0x80 && c <= 0x9f && strings.HasPrefix(name, "iso8859_"):
			r = rune(c)
		default:
			r = table.DecodeByte(c)
		}
		out.WriteRune(r)
	}
	return out.String()
}

// Decode is bytes.decode(charset, errors="replace"), as UTF-8 where the charset is unknown.
func Decode(body []byte, charset string) string {
	name := codecName(charset)
	switch name {
	case "ascii":
		var out strings.Builder
		for _, c := range body {
			if c >= 0x80 {
				out.WriteRune('\uFFFD')
				continue
			}
			out.WriteByte(c)
		}
		return out.String()
	case "utf_8_sig":
		return strings.TrimPrefix(pyurl.DecodeUTF8(body), "\uFEFF")
	}
	if codec, ok := codecs[name]; ok {
		if table, single := codec.(*charmap.Charmap); single {
			return decodeTable(table, name, body)
		}
		if text, err := codec.NewDecoder().Bytes(body); err == nil {
			return string(text)
		}
	}
	return pyurl.DecodeUTF8(body)
}
