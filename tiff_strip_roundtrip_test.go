package exiftool

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"testing"
)

// Read the single LZW strip in the pinned upstream classic TIFF fixture.
// Strip offsets may move when metadata changes; the compressed bytes must not.
func upstreamTIFFStrip(t *testing.T, data []byte) []byte {
	t.Helper()
	if len(data) < 8 || string(data[:4]) != "MM\x00\x2a" {
		t.Fatal("expected big-endian TIFF")
	}
	be := binary.BigEndian
	ifd := uint64(be.Uint32(data[4:8]))
	if ifd < 8 || ifd+2 > uint64(len(data)) {
		t.Fatal("invalid TIFF directory offset")
	}
	count := uint64(be.Uint16(data[ifd:]))
	if ifd+2+12*count+4 > uint64(len(data)) {
		t.Fatal("truncated TIFF directory")
	}
	values := make(map[uint16]uint32)
	for i := range count {
		at := ifd + 2 + 12*i
		e := data[at : at+12]
		tag := be.Uint16(e)
		switch tag {
		case 256, 257, 259, 273, 278, 279:
			if _, ok := values[tag]; ok || be.Uint32(e[4:]) != 1 {
				t.Fatalf("expected one scalar TIFF entry for tag %d", tag)
			}
			switch be.Uint16(e[2:]) {
			case 3:
				values[tag] = uint32(be.Uint16(e[8:]))
			case 4:
				values[tag] = be.Uint32(e[8:])
			default:
				t.Fatalf("unexpected TIFF field type for tag %d", tag)
			}
		}
	}
	if values[256] != 160 || values[257] != 120 || values[259] != 5 || values[278] != 120 {
		t.Fatal("TIFF geometry or compression differs from the upstream fixture")
	}
	start, n := uint64(values[273]), uint64(values[279])
	if n != 1048 || start < 8 || start+n > uint64(len(data)) {
		t.Fatal("invalid TIFF strip")
	}
	return data[start : start+n]
}

func TestUpstreamTIFFMetadataPreservesCompressedStrip(t *testing.T) {
	const tag = "XMP-dc:Title"
	src := filepath.Join("testdata", "corpus", "ExifTool.tif")
	original := fixtureBytes(t, src)
	strip := upstreamTIFFStrip(t, original)

	if _, ok := read(t, src, ReadOptions{}).Get(tag); ok {
		t.Fatalf("upstream fixture already contains %s", tag)
	}
	dir := t.TempDir()
	prev := src
	for _, step := range []struct {
		name string
		edit Edit
		want string
	}{
		{"added", Set(tag, "初回"), "初回"},
		{"edited", Set(tag, "Second"), "Second"},
		{"deleted", Delete(tag), ""},
		{"restored", Set(tag, "初回"), "初回"},
	} {
		dst := filepath.Join(dir, step.name+".tif")
		writeFixture(t, prev, dst, step.edit)
		doc := read(t, dst, ReadOptions{})
		if step.want == "" {
			if _, ok := doc.Get(tag); ok {
				t.Fatalf("%s: %s still readable after deletion", step.name, tag)
			}
		} else {
			expectFixtureTag(t, doc, tag, step.want)
		}
		if got := upstreamTIFFStrip(t, fixtureBytes(t, dst)); !bytes.Equal(got, strip) {
			t.Fatalf("%s: compressed TIFF strip changed", step.name)
		}
		prev = dst
	}
	if !bytes.Equal(fixtureBytes(t, src), original) {
		t.Fatal("source TIFF changed")
	}
}
