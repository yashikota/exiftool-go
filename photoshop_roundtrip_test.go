package exiftool

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"slices"
	"testing"
)

// Adapt ExifTool 13.69's Photoshop.t test 3 using the same upstream fixture.
func TestUpstreamPhotoshopMetadataPreservesImage(t *testing.T) {
	src := corpusPath("Photoshop.psd")
	dst := filepath.Join(t.TempDir(), "edited.psd")
	before := fixtureBytes(t, src)
	beforePixels, beforeTrailer := fixturePSDImage(t, before)
	if len(beforePixels) != 98 || len(beforeTrailer) != 75 {
		t.Fatalf("unexpected upstream PSD image/trailer lengths: %d/%d", len(beforePixels), len(beforeTrailer))
	}
	writeFixture(t, src, dst,
		Set("XResolution", 120), Set("YResolution", 120),
		Set("Creator", "Phil Harvey"), Set("By-line", "Phil Again"),
		Set("PhotoMechanic:Tagged", "No"))

	doc := read(t, dst, ReadOptions{})
	for _, group := range []string{"Photoshop", "IFD0", "IFD1"} {
		want := "120"
		if group == "IFD1" {
			want = "72"
		}
		for _, axis := range []string{"X", "Y"} {
			expectFixtureTag(t, doc, group+":"+axis+"Resolution", want)
		}
	}
	if got := get(t, doc, "XMP-dc:Creator").Strings(); !slices.Equal(got, []string{"Phil Harvey"}) {
		t.Fatalf("XMP Creator = %q, want [Phil Harvey]", got)
	}
	if got := get(t, doc, "IPTC:By-line").Strings(); !slices.Equal(got, []string{"Phil Again"}) {
		t.Fatalf("IPTC By-line = %q, want [Phil Again]", got)
	}
	expectFixtureTag(t, doc, "PhotoMechanic:Tagged", "No")
	expectFixtureTag(t, doc, "IPTC:By-lineTitle", "Supreme leader")

	after := fixtureBytes(t, dst)
	afterPixels, afterTrailer := fixturePSDImage(t, after)
	if !bytes.Equal(before[:26], after[:26]) || !bytes.Equal(beforePixels, afterPixels) {
		t.Fatal("PSD image geometry or RLE pixel bytes changed")
	}
	if len(afterTrailer) == 0 || bytes.Equal(beforeTrailer, afterTrailer) {
		t.Fatal("expected the separate Photo Mechanic trailer to be rewritten")
	}
	if !bytes.Equal(before, fixtureBytes(t, src)) {
		t.Fatal("the source PSD changed while writing a copy")
	}
}

// fixturePSDImage handles the PSD v1/RLE format used by this fixture. The
// Photo Mechanic trailer is not image data: it begins after the last row.
func fixturePSDImage(t *testing.T, data []byte) (image, trailer []byte) {
	t.Helper()
	const headerSize = 26
	size := uint64(len(data))
	if size < headerSize || string(data[:4]) != "8BPS" || binary.BigEndian.Uint16(data[4:6]) != 1 {
		t.Fatal("expected a PSD v1 header")
	}
	channels := uint64(binary.BigEndian.Uint16(data[12:14]))
	rows := channels * uint64(binary.BigEndian.Uint32(data[14:18]))
	pos := uint64(headerSize)
	// Color mode data, image resources, and layer/mask info.
	for range 3 {
		if size-pos < 4 {
			t.Fatal("truncated PSD section length")
		}
		span := uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
		pos += 4
		if span > size-pos {
			t.Fatal("truncated PSD section")
		}
		pos += span
	}
	start := pos
	if size-pos < 2 || binary.BigEndian.Uint16(data[pos:pos+2]) != 1 {
		t.Fatal("expected RLE-compressed PSD image data")
	}
	pos += 2
	if rows == 0 || rows > (size-pos)/2 {
		t.Fatal("invalid PSD RLE row table")
	}
	tableEnd := pos + rows*2
	pixels := tableEnd
	for pos < tableEnd {
		rowBytes := uint64(binary.BigEndian.Uint16(data[pos : pos+2]))
		if rowBytes == 0 || rowBytes > size-pixels {
			t.Fatal("invalid PSD compressed row")
		}
		pixels += rowBytes
		pos += 2
	}
	return data[start:pixels], data[pixels:]
}
