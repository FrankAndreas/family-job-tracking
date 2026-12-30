package apitest

// Invented PDFs and photos, made as the tests run: written byte by byte, or with qpdf.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Objects is a PDF of these objects, numbered as given; the first is the catalog.
func Objects(objects map[int]string) []byte {
	var out bytes.Buffer
	out.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offsets := map[int]int{}
	numbers := slices.Sorted(maps.Keys(objects))
	for _, n := range numbers {
		offsets[n] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", n, objects[n])
	}
	size, start := numbers[len(numbers)-1]+1, out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", size)
	for n := 1; n < size; n++ {
		if at, ok := offsets[n]; ok {
			fmt.Fprintf(&out, "%010d 00000 n \n", at)
		} else {
			out.WriteString("0000000000 65535 f \n")
		}
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", size, start)
	return out.Bytes()
}

// Stream is an object of these bytes; extra are more entries of its dictionary.
func Stream(content, extra string) string {
	return fmt.Sprintf("<< /Length %d %s>>\nstream\n%s\nendstream", len(content), extra, content)
}

// Document are the objects of a PDF of one page for each text, A4, with the text on it: the catalog is 1, the page tree
// 2, the font 3, and page i (from 0) is 4+2i with its content after it.
func Document(texts ...string) map[int]string {
	objects := map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R >>",
		3: "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var kids []string
	for i, text := range texts {
		page := 4 + 2*i
		kids = append(kids, fmt.Sprintf("%d 0 R", page))
		objects[page] = fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] "+
			"/Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", page+1)
		objects[page+1] = Stream("BT /F1 24 Tf 72 700 Td ("+text+") Tj ET", "")
	}
	objects[2] = fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", len(texts), strings.Join(kids, " "))
	return objects
}

// PDF is a PDF of one page for each text.
func PDF(texts ...string) []byte { return Objects(Document(texts...)) }

// Pages is a PDF of n pages.
func Pages(n int) []byte {
	texts := make([]string, n)
	for i := range texts {
		texts[i] = fmt.Sprintf("Seite %d", i+1)
	}
	return PDF(texts...)
}

// Qpdf is what qpdf makes of the PDF with these arguments.
func Qpdf(t testing.TB, data []byte, args ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.pdf"), filepath.Join(dir, "out.pdf")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if said, err := exec.Command("qpdf", append(args, in, out)...).CombinedOutput(); err != nil {
		t.Fatalf("qpdf %v: %v: %s", args, err, said)
	}
	made, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return made
}

// Encrypted is the PDF with these passwords ("" for a user password: it opens, but may be locked against editing).
func Encrypted(t testing.TB, data []byte, user, owner string) []byte {
	t.Helper()
	return Qpdf(t, data, "--encrypt", "--user-password="+user, "--owner-password="+owner, "--bits=256",
		"--modify=none", "--")
}

// Picture is a picture of one colour, red unless another is given.
func Picture(width, height int, c color.Color) image.Image {
	if c == nil {
		c = color.RGBA{R: 255, A: 255}
	}
	picture := image.NewNRGBA(image.Rect(0, 0, width, height))
	pixel := color.NRGBAModel.Convert(c).(color.NRGBA)
	for i := 0; i < len(picture.Pix); i += 4 {
		copy(picture.Pix[i:], []byte{pixel.R, pixel.G, pixel.B, pixel.A})
	}
	return picture
}

// PNG is a picture as a PNG file.
func PNG(t testing.TB, picture image.Image) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, picture); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// JPEG is a picture as a JPEG file, with its EXIF orientation unless that is 0.
func JPEG(t testing.TB, picture image.Image, orientation int) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := jpeg.Encode(&out, picture, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	raw := out.Bytes()
	if orientation == 0 {
		return raw
	}
	// An APP1 of one tag, behind the start of the image
	exif := []byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
	binary.BigEndian.PutUint16(exif[24:], uint16(orientation))
	segment := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(len(exif)+2))
	return slices.Concat(raw[:2], segment, exif, raw[2:])
}
