package exiftool

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Upstream t/PDF.t exercises both an existing Info/XMP document and a
// document without either; PDF-update:all rolls back incremental updates.
func TestUpstreamPDFMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, path, tag string
		wantExisting    bool
	}{
		{"existing_info", corpusPath("PDF.pdf"), "PDF:Creator", true},
		{"create_info", filepath.Join("testdata", "PDF2.pdf"), "PDF:Author", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := fixtureBytes(t, tc.path)
			if !bytes.HasPrefix(source, []byte("%PDF-")) {
				t.Fatal("fixture is not a PDF")
			}
			before := read(t, tc.path, ReadOptions{})
			if _, ok := before.Get(tc.tag); ok != tc.wantExisting {
				t.Fatalf("unexpected presence of %s in the input: %t", tc.tag, ok)
			}
			dir := t.TempDir()
			checkPDF := func(t *testing.T, path string) *Document {
				t.Helper()
				data := fixtureBytes(t, path)
				if len(data) <= len(source) || !bytes.HasPrefix(data, source) ||
					!bytes.HasSuffix(bytes.TrimSpace(data), []byte("%%EOF")) {
					t.Fatal("expected a nonempty incremental PDF revision that preserves the original document")
				}
				doc := read(t, path, ReadOptions{})
				expectFixtureTag(t, doc, "FileType", "PDF")
				expectFixtureTag(t, doc, "PageCount", "1")
				return doc
			}
			first := filepath.Join(dir, "first.pdf")
			writeFixture(t, tc.path, first, Set(tc.tag, "O'Brien"), Set("XMP-dc:Title", "書き込みテスト"))
			doc := checkPDF(t, first)
			expectFixtureTag(t, doc, tc.tag, "O'Brien")
			expectFixtureTag(t, doc, "XMP-dc:Title", "書き込みテスト")

			second := filepath.Join(dir, "edited.pdf")
			t.Run("edit", func(t *testing.T) {
				writeFixture(t, first, second, Set(tc.tag, "Second"))
				doc := checkPDF(t, second)
				expectFixtureTag(t, doc, tc.tag, "Second")
				expectFixtureTag(t, doc, "XMP-dc:Title", "書き込みテスト")
			})
			t.Run("delete_info_tag", func(t *testing.T) {
				dst := filepath.Join(dir, "deleted.pdf")
				writeFixture(t, first, dst, Delete(tc.tag))
				doc := checkPDF(t, dst)
				if _, ok := doc.Get(tc.tag); ok {
					t.Fatalf("%s still readable after deletion", tc.tag)
				}
				expectFixtureTag(t, doc, "XMP-dc:Title", "書き込みテスト")
			})
			t.Run("revert_incremental_metadata", func(t *testing.T) {
				dst := filepath.Join(dir, "reverted.pdf")
				writeFixture(t, first, dst, Delete("PDF-update:all"))
				if !bytes.Equal(fixtureBytes(t, dst), source) {
					t.Fatal("reverting PDF updates did not reproduce the original bytes")
				}
			})
			t.Run("update_in_place", func(t *testing.T) {
				path := filepath.Join(dir, "in-place.pdf")
				if err := os.WriteFile(path, source, 0o600); err != nil {
					t.Fatal(err)
				}
				res, err := testEngine.UpdateFile(t.Context(), path, []Edit{Set(tc.tag, "In place")}, WriteOptions{})
				if err != nil || !res.Changed {
					t.Fatalf("UpdateFile = %+v, %v", res, err)
				}
				expectFixtureTag(t, checkPDF(t, path), tc.tag, "In place")
			})
			if !bytes.Equal(fixtureBytes(t, tc.path), source) {
				t.Fatal("copy writes changed the source PDF")
			}
		})
	}
}

// PNG.t covers native and embedded metadata; RIFF.t covers EXIF and XMP in
// WebP. The raster checks are independent of ExifTool's metadata reader.
func TestUpstreamImageMetadataRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name, tag string
		unchanged func(*testing.T, []byte, []byte)
	}{
		{"PNG.png", "EXIF:Artist", checkDecodedImage},
		{"ExifTool.jpg", "EXIF:Artist", checkDecodedImage},
		{"GIF.gif", "XMP-dc:Title", checkGIFFrames},
		{"RIFF.webp", "EXIF:UserComment", checkWebPImageChunks},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := corpusPath(tc.name)
			original := fixtureBytes(t, src)
			dir, ext := t.TempDir(), filepath.Ext(tc.name)
			first := filepath.Join(dir, "first"+ext)
			writeFixture(t, src, first, Set(tc.tag, "First"))
			expectFixtureTag(t, read(t, first, ReadOptions{}), tc.tag, "First")
			tc.unchanged(t, original, fixtureBytes(t, first))

			t.Run("edit", func(t *testing.T) {
				dst := filepath.Join(dir, "edited"+ext)
				writeFixture(t, first, dst, Set(tc.tag, "Second"))
				expectFixtureTag(t, read(t, dst, ReadOptions{}), tc.tag, "Second")
				tc.unchanged(t, original, fixtureBytes(t, dst))
			})
			t.Run("delete", func(t *testing.T) {
				dst := filepath.Join(dir, "deleted"+ext)
				writeFixture(t, first, dst, Delete(tc.tag))
				if _, ok := read(t, dst, ReadOptions{}).Get(tc.tag); ok {
					t.Fatalf("%s still readable after deletion", tc.tag)
				}
				tc.unchanged(t, original, fixtureBytes(t, dst))
			})
			if !bytes.Equal(fixtureBytes(t, src), original) {
				t.Fatal("copy writes changed the image fixture")
			}
		})
	}
}

func writeFixture(t *testing.T, src, dst string, edits ...Edit) {
	t.Helper()
	res, err := testEngine.WriteFile(t.Context(), src, dst, edits, WriteOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("WriteFile(%s) = %+v, %v", filepath.Base(dst), res, err)
	}
}

func expectFixtureTag(t *testing.T, doc *Document, name, want string) {
	t.Helper()
	if got := get(t, doc, name).String(); got != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}

func fixtureBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func checkDecodedImage(t *testing.T, before, after []byte) {
	t.Helper()
	a, af, err := image.Decode(bytes.NewReader(before))
	if err != nil {
		t.Fatalf("decode input image: %v", err)
	}
	b, bf, err := image.Decode(bytes.NewReader(after))
	if err != nil {
		t.Fatalf("decode edited image: %v", err)
	}
	if af != bf {
		t.Fatalf("decoder format changed from %s to %s", af, bf)
	}
	checkSamePixels(t, a, b)
}

func checkSamePixels(t *testing.T, a, b image.Image) {
	t.Helper()
	if a.Bounds() != b.Bounds() {
		t.Fatalf("image bounds changed: %v -> %v", a.Bounds(), b.Bounds())
	}
	r := a.Bounds()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if color.NRGBA64Model.Convert(a.At(x, y)) != color.NRGBA64Model.Convert(b.At(x, y)) {
				t.Fatalf("pixel (%d,%d) changed", x, y)
			}
		}
	}
}

func checkGIFFrames(t *testing.T, before, after []byte) {
	t.Helper()
	a, err := gif.DecodeAll(bytes.NewReader(before))
	if err != nil {
		t.Fatalf("decode input GIF: %v", err)
	}
	b, err := gif.DecodeAll(bytes.NewReader(after))
	if err != nil {
		t.Fatalf("decode edited GIF: %v", err)
	}
	if len(a.Image) != len(b.Image) || a.LoopCount != b.LoopCount ||
		a.Config.Width != b.Config.Width || a.Config.Height != b.Config.Height ||
		a.BackgroundIndex != b.BackgroundIndex || !slices.Equal(a.Delay, b.Delay) ||
		!slices.Equal(a.Disposal, b.Disposal) {
		t.Fatal("GIF frame geometry, timing, disposal, background or looping changed")
	}
	for i := range a.Image {
		checkSamePixels(t, a.Image[i], b.Image[i])
	}
}

func checkWebPImageChunks(t *testing.T, before, after []byte) {
	t.Helper()
	a, b := webpImageChunks(t, before), webpImageChunks(t, after)
	if len(a) != len(b) {
		t.Fatal("WebP image chunk count changed")
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			t.Fatalf("WebP image chunk %d changed", i)
		}
	}
}

// Store only encoded image and alpha payloads; metadata can legitimately
// change the RIFF length and VP8X feature flags.
func webpImageChunks(t *testing.T, data []byte) [][]byte {
	t.Helper()
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" ||
		uint64(binary.LittleEndian.Uint32(data[4:8]))+8 != uint64(len(data)) {
		t.Fatal("invalid WebP container")
	}
	var images [][]byte
	hasImage := false
	for data = data[12:]; len(data) > 0; {
		if len(data) < 8 {
			t.Fatal("truncated WebP chunk")
		}
		n := uint64(binary.LittleEndian.Uint32(data[4:8]))
		next := 8 + n + n%2
		if next > uint64(len(data)) {
			t.Fatal("WebP chunk exceeds the container")
		}
		switch string(data[:4]) {
		case "VP8 ", "VP8L":
			hasImage = n > 0
			images = append(images, data[:8+n])
		case "ALPH":
			images = append(images, data[:8+n])
		}
		data = data[next:]
	}
	if !hasImage {
		t.Fatal("fixture has no encoded WebP image")
	}
	return images
}
