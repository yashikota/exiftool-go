package exiftool

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

type dngRaster struct {
	w, h uint32
	data []byte
}

// Follow the four referenced blocks in the pinned classic TIFF fixture without
// using ExifTool. The offsets themselves are allowed to change after a write.
func dngRasters(t *testing.T, b []byte) [4]dngRaster {
	t.Helper()
	if len(b) < 8 || string(b[:4]) != "MM\x00\x2a" {
		t.Fatal("expected big-endian classic TIFF")
	}
	order := binary.BigEndian
	block := func(offset, size uint64) []byte {
		t.Helper()
		if offset > uint64(len(b)) || size > uint64(len(b))-offset {
			t.Fatalf("TIFF block %d+%d outside %d bytes", offset, size, len(b))
		}
		return b[offset : offset+size]
	}
	seen := make(map[uint32]bool)
	directory := func(offset uint32) map[uint16][]uint32 {
		t.Helper()
		if offset < 8 || seen[offset] {
			t.Fatalf("missing or repeated IFD offset %d", offset)
		}
		seen[offset] = true
		count := uint64(order.Uint16(block(uint64(offset), 2)))
		entries := block(uint64(offset)+2, 12*count+4)
		fields := make(map[uint16][]uint32)
		for i := uint64(0); i < count; i++ {
			entry := entries[12*i : 12*(i+1)]
			tag := order.Uint16(entry)
			switch tag {
			case 256, 257, 273, 279, 324, 325, 330:
			default:
				continue
			}
			typ, n := order.Uint16(entry[2:]), uint64(order.Uint32(entry[4:]))
			if _, duplicate := fields[tag]; duplicate || n == 0 || n > 3 {
				t.Fatalf("unexpected TIFF tag %d count %d", tag, n)
			}
			width := uint64(4)
			switch typ {
			case 3:
				width = 2
			case 4, 13:
			default:
				t.Fatalf("unexpected TIFF tag %d type %d", tag, typ)
			}
			values := entry[8:]
			if n*width > 4 {
				values = block(uint64(order.Uint32(values)), n*width)
			}
			for j := uint64(0); j < n; j++ {
				if width == 2 {
					fields[tag] = append(fields[tag], uint32(order.Uint16(values[j*width:])))
				} else {
					fields[tag] = append(fields[tag], order.Uint32(values[j*width:]))
				}
			}
		}
		return fields
	}
	root := order.Uint32(b[4:])
	ifd := directory(root)
	if len(ifd[330]) != 3 {
		t.Fatalf("SubIFDs = %v, want three", ifd[330])
	}
	ifds := [4]map[uint16][]uint32{ifd}
	for i, offset := range ifd[330] {
		ifds[i+1] = directory(offset)
	}
	var out [4]dngRaster
	for i, fields := range ifds {
		one := func(tag uint16) uint32 {
			t.Helper()
			if values := fields[tag]; len(values) == 1 && values[0] != 0 {
				return values[0]
			}
			t.Fatalf("IFD %d missing scalar tag %d", i, tag)
			return 0
		}
		offsetTag, sizeTag := uint16(273), uint16(279)
		if i == 1 {
			offsetTag, sizeTag = 324, 325
		}
		offset, size := one(offsetTag), one(sizeTag)
		if offset < 8 {
			t.Fatalf("IFD %d raster overlaps header", i)
		}
		out[i] = dngRaster{one(256), one(257), block(uint64(offset), uint64(size))}
	}
	return out
}

func TestUpstreamDNGOwnerNamePreservesRasters(t *testing.T) {
	// ExifTool 13.69, t/DNG.t case 3: only the unqualified OwnerName
	// operation. The protected OriginalDecisionData edit is not part of it.
	src := copyTestdata(t, filepath.Join("corpus", "DNG.dng"), "DNG.dng")
	dst := filepath.Join(t.TempDir(), "edited.dng")
	load := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	input := load(src)
	w := WriteOptions{APIOptions: map[string]any{"IgnoreMinorErrors": 1}}
	write, err := testEngine.WriteFile(t.Context(), src, dst, []Edit{Set("OwnerName", "Just Me")}, w)
	if err != nil || !write.Changed {
		t.Fatalf("WriteFile: %+v, %v", write, err)
	}

	actual := make(map[string][]string)
	for _, tag := range read(t, dst, ReadOptions{}).Tags {
		if tag.Name == "OwnerName" {
			actual[tag.Group1] = append(actual[tag.Group1], tag.String())
		}
	}
	for _, group := range []string{"XMP-aux", "ExifIFD", "Canon"} {
		if values := actual[group]; len(values) != 1 || values[0] != "Just Me" {
			t.Errorf("%s OwnerName = %q, want one value Just Me", group, values)
		}
	}

	before, after := dngRasters(t, input), dngRasters(t, load(dst))
	// Fixture-specific sizes; the last three blocks are dummy payloads.
	for i, want := range [4][3]uint32{{8, 8, 192}, {3516, 2328, 22}, {1024, 683, 26}, {3456, 2304, 29}} {
		x, y := before[i], after[i]
		if x.w != want[0] || x.h != want[1] || uint32(len(x.data)) != want[2] {
			t.Fatalf("fixture raster %d: %dx%d, %d bytes", i, x.w, x.h, len(x.data))
		}
		if y.w != x.w || y.h != x.h || !bytes.Equal(y.data, x.data) {
			t.Errorf("raster %d changed: %dx%d, %d bytes after write", i, y.w, y.h, len(y.data))
		}
	}
	if !bytes.Equal(load(src), input) {
		t.Error("WriteFile changed the original DNG")
	}
}
