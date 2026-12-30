package dossier

// A photo's page: the JPEG as it is (/DCTDecode) on an A4 page, written by hand.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// A4 at 150 dpi: sharp enough to read, small enough to send by e-mail
	pageWidth, pageHeight = 1240, 1754
	jpegQuality           = 80
	// maxPixels is where Pillow refuses a picture
	maxPixels = 178_956_970
	// maxProgressive is the limit of a progressive JPEG, which is taken apart as a whole: measured 210 MB for 50
	// megapixels and 600 MB for maxPixels. Any other is read at the size needed, in 65 MB. Phones make those
	maxProgressive = 60_000_000
	// headerSize is how much of a photo is looked at for its header; a thumbnail and colour profiles come before it
	headerSize = 1 << 20
)

type jpegHeader struct {
	width, height, components int
	adobe, progressive        bool
}

// readJPEG is what the header of a JPEG says of its picture.
func readJPEG(data []byte) (jpegHeader, error) {
	var found jpegHeader
	bad := errors.New("dossier: no JPEG")
	if len(data) < 2 || data[0] != 0xff || data[1] != 0xd8 {
		return found, bad
	}
	for at := 2; at+4 <= len(data); {
		if data[at] != 0xff {
			return found, bad
		}
		marker := data[at+1]
		if marker == 0xff { // a fill byte
			at++
			continue
		}
		length := int(binary.BigEndian.Uint16(data[at+2:]))
		if length < 2 || at+2+length > len(data) {
			return found, bad
		}
		segment := data[at+4 : at+2+length]
		switch {
		case marker == 0xee && bytes.HasPrefix(segment, []byte("Adobe")):
			found.adobe = true
		// A frame's header: SOF, but not DHT (c4), JPG (c8) or DAC (cc)
		case marker >= 0xc0 && marker <= 0xcf && marker != 0xc4 && marker != 0xc8 && marker != 0xcc:
			if len(segment) < 6 || segment[0] != 8 {
				return found, bad
			}
			found.height = int(binary.BigEndian.Uint16(segment[1:]))
			found.width = int(binary.BigEndian.Uint16(segment[3:]))
			found.components = int(segment[5])
			found.progressive = marker&3 == 2
			if found.width < 1 || found.height < 1 {
				return found, bad
			}
			return found, nil
		}
		at += 2 + length
	}
	return found, bad
}

// points are pixels of 150 dpi in points.
func points(pixels float64) string { return fmt.Sprintf("%.2f", pixels*72/150) }

// pagePDF is a PDF of one A4 page with the JPEG centred on it, at 150 dpi.
func pagePDF(jpeg []byte) ([]byte, error) {
	h, err := readJPEG(jpeg)
	if err != nil {
		return nil, err
	}
	space, ok := map[int]string{1: "/DeviceGray", 3: "/DeviceRGB", 4: "/DeviceCMYK"}[h.components]
	if !ok {
		return nil, fmt.Errorf("dossier: a JPEG of %d colours", h.components)
	}
	// Adobe writes CMYK inverted
	if h.components == 4 && h.adobe {
		space += " /Decode [1 0 1 0 1 0 1 0]"
	}
	left, bottom := (pageWidth-h.width)/2, pageHeight-h.height-(pageHeight-h.height)/2
	content := fmt.Sprintf("q %s 0 0 %s %s %s cm /Im Do Q", points(float64(h.width)), points(float64(h.height)),
		points(float64(left)), points(float64(bottom)))

	var out bytes.Buffer
	var offsets []int
	object := func(format string, args ...any) {
		offsets = append(offsets, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n", len(offsets))
		fmt.Fprintf(&out, format, args...)
		out.WriteString("\nendobj\n")
	}
	out.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	object("<< /Type /Catalog /Pages 2 0 R >>")
	object("<< /Type /Pages /Count 1 /Kids [3 0 R] >>")
	object("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %s %s] /Resources << /XObject << /Im 5 0 R >> >> "+
		"/Contents 4 0 R >>", points(pageWidth), points(pageHeight))
	object("<< /Length %d >>\nstream\n%s\nendstream", len(content), content)
	object("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace %s /BitsPerComponent 8 "+
		"/Filter /DCTDecode /Length %d >>\nstream\n%s\nendstream", h.width, h.height, space, len(jpeg), jpeg)
	start := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, at := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", at)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, start)
	return out.Bytes(), nil
}
