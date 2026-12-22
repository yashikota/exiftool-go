package exiftool

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"testing"
)

// nefPayloads follows only the three image references of the pinned Nikon.nef
// fixture. The small upstream sample has trimmed image data, not full rasters.
func nefPayloads(t *testing.T, data []byte) [3][]byte {
	t.Helper()
	if len(data) < 8 || string(data[:4]) != "II\x2a\x00" {
		t.Fatal("expected little-endian classic TIFF")
	}
	order := binary.LittleEndian
	block := func(offset, size uint64) []byte {
		t.Helper()
		if offset < 8 || offset > uint64(len(data)) || size > uint64(len(data))-offset {
			t.Fatalf("NEF block %d+%d outside %d bytes", offset, size, len(data))
		}
		return data[offset : offset+size]
	}
	seen := make(map[uint32]bool)
	directory := func(offset uint32) map[uint16][]uint32 {
		t.Helper()
		if seen[offset] {
			t.Fatalf("repeated NEF IFD offset %d", offset)
		}
		seen[offset] = true
		count := uint64(order.Uint16(block(uint64(offset), 2)))
		entries := block(uint64(offset)+2, 12*count+4)
		fields := make(map[uint16][]uint32)
		for i := uint64(0); i < count; i++ {
			entry := entries[12*i : 12*(i+1)]
			tag := order.Uint16(entry)
			switch tag {
			case 273, 279, 330, 513, 514:
			default:
				continue
			}
			if _, ok := fields[tag]; ok {
				t.Fatalf("duplicate NEF tag %d", tag)
			}
			typ, n := order.Uint16(entry[2:]), order.Uint32(entry[4:])
			if n != 1 && (tag != 330 || n != 2) {
				t.Fatalf("NEF tag %d has unexpected count %d", tag, n)
			}
			switch typ {
			case 3:
				for j := uint32(0); j < n; j++ {
					fields[tag] = append(fields[tag], uint32(order.Uint16(entry[8+2*j:])))
				}
			case 4, 13:
				values := entry[8:]
				if n == 2 {
					values = block(uint64(order.Uint32(values)), 8)
				}
				for j := uint32(0); j < n; j++ {
					fields[tag] = append(fields[tag], order.Uint32(values[4*j:]))
				}
			default:
				t.Fatalf("NEF tag %d has unexpected type %d", tag, typ)
			}
		}
		return fields
	}
	root := directory(order.Uint32(data[4:]))
	sub := root[330]
	if len(sub) != 2 {
		t.Fatalf("expected two Nikon SubIFDs, got %v", sub)
	}
	dirs := [3]map[uint16][]uint32{root, directory(sub[0]), directory(sub[1])}
	var out [3][]byte
	for i, dir := range dirs {
		tags := [2]uint16{273, 279}
		if i == 1 {
			tags = [2]uint16{513, 514}
		}
		offset, size := dir[tags[0]], dir[tags[1]]
		if len(offset) != 1 || len(size) != 1 || size[0] == 0 {
			t.Fatalf("NEF IFD %d lacks its image span", i)
		}
		out[i] = block(uint64(offset[0]), uint64(size[0]))
	}
	return out
}

func TestUpstreamNEFCaptionPreservesImageSpans(t *testing.T) {
	// ExifTool 13.69, t/Nikon.t case 8: port only its caption edit.
	// Also delete and restore the caption, keeping the unrelated IPTC fields.
	src := copyTestdata(t, filepath.Join("corpus", "Nikon.nef"), "Nikon.nef")
	input := fixtureBytes(t, src)
	before := nefPayloads(t, input)
	for i, want := range [3]int{18, 29, 18} {
		if len(before[i]) != want {
			t.Fatalf("fixture image span %d = %d bytes, want %d", i, len(before[i]), want)
		}
	}
	const tag = "IPTC:Caption-Abstract"
	check := func(path string, want *string) {
		t.Helper()
		doc := read(t, path, ReadOptions{})
		if want == nil {
			if _, ok := doc.Get(tag); ok {
				t.Error("deleted IPTC caption is still present")
			}
		} else {
			expectFixtureTag(t, doc, tag, *want)
		}
		expectFixtureTag(t, doc, "IPTC:City", "Kingston")
		expectFixtureTag(t, doc, "IPTC:Province-State", "Ontario")
		for i, span := range nefPayloads(t, fixtureBytes(t, path)) {
			if !bytes.Equal(before[i], span) {
				t.Errorf("%s: NEF image span %d changed", filepath.Base(path), i)
			}
		}
	}
	original, edited := "A caption", "A new caption"
	check(src, &original)
	out := t.TempDir()
	prev := src
	for _, step := range []struct {
		file string
		edit Edit
		want *string
	}{
		{"edited.nef", Set(tag, edited), &edited},
		{"deleted.nef", Delete(tag), nil},
		{"restored.nef", Set(tag, original), &original},
	} {
		dst := filepath.Join(out, step.file)
		result, err := testEngine.WriteFile(t.Context(), prev, dst, []Edit{step.edit},
			WriteOptions{APIOptions: map[string]any{"IgnoreMinorErrors": 1}})
		if err != nil || !result.Changed {
			t.Fatalf("WriteFile(%s): %+v, %v", step.file, result, err)
		}
		check(dst, step.want)
		prev = dst
	}
	if !bytes.Equal(input, fixtureBytes(t, src)) {
		t.Error("WriteFile changed the original Nikon.nef")
	}
}
