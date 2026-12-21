package exiftool

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestAVIFGainMapEXIF(t *testing.T) {
	src := filepath.Join("testdata", "QuickTime.avif")
	original := readAVIFGainMap(t, src)
	if original.exifID != 0 || original.groupID != 4 {
		t.Fatalf("expected the source to have no EXIF and alternate group 4, got %+v", original)
	}
	if _, ok := read(t, src, ReadOptions{}).Get("EXIF:Artist"); ok {
		t.Fatal("source already has an EXIF Artist tag")
	}
	dir := t.TempDir()
	write := func(t *testing.T, from, name, artist string) string {
		t.Helper()
		dst := filepath.Join(dir, name+".avif")
		res, err := testEngine.WriteFile(t.Context(), from, dst, []Edit{Set("EXIF:Artist", artist)}, WriteOptions{})
		if err != nil || !res.Changed {
			t.Fatalf("WriteFile = %+v, %v", res, err)
		}
		if got := get(t, read(t, dst, ReadOptions{}), "EXIF:Artist").String(); got != artist {
			t.Fatalf("EXIF Artist = %q, want %q", got, artist)
		}
		return dst
	}
	checkGraph := func(t *testing.T, got avifGainMap) {
		t.Helper()
		if got.primary != original.primary || got.groupID != original.groupID ||
			!bytes.Equal(got.alternatives, original.alternatives) ||
			!bytes.Equal(got.derivedImages, original.derivedImages) {
			t.Fatalf("gain-map relationships changed: before %+v, after %+v", original, got)
		}
	}
	added := write(t, src, "added", "First")
	t.Run("add EXIF", func(t *testing.T) {
		got := readAVIFGainMap(t, added)
		checkGraph(t, got)
		if got.exifID == 0 || got.exifID == got.groupID {
			t.Fatalf("expected one EXIF item separate from alternate group %d, got EXIF %d", got.groupID, got.exifID)
		}
	})
	t.Run("edit existing EXIF", func(t *testing.T) {
		before := readAVIFGainMap(t, added)
		if before.exifID == 0 || before.exifID == before.groupID {
			t.Fatal("the seeded file needs one valid EXIF item to test editing")
		}
		edited := write(t, added, "edited", "Second")
		got := readAVIFGainMap(t, edited)
		checkGraph(t, got)
		if got.exifID != before.exifID {
			t.Fatalf("editing changed the EXIF item ID from %d to %d", before.exifID, got.exifID)
		}
	})
}

type avifGainMap struct {
	primary       uint16
	groupID       uint32
	exifID        uint32
	alternatives  []byte
	derivedImages []byte
}

// readAVIFGainMap examines the small, versioned boxes in this specific test
// fixture. It deliberately does not depend on ExifTool or an HDR decoder.
func readAVIFGainMap(t *testing.T, path string) avifGainMap {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	meta := avifTestBox(t, data, "meta")
	if len(meta) < 4 || meta[0] != 0 {
		t.Fatal("unexpected meta header")
	}
	meta = meta[4:]
	pitm := avifTestBox(t, meta, "pitm")
	altr := avifTestBox(t, avifTestBox(t, meta, "grpl"), "altr")
	iref := avifTestBox(t, meta, "iref")
	iinf := avifTestBox(t, meta, "iinf")
	if len(pitm) != 6 || pitm[0] != 0 || len(altr) < 12 || altr[0] != 0 ||
		len(iref) < 4 || iref[0] != 0 || len(iinf) < 6 || iinf[0] != 0 {
		t.Fatal("unexpected AVIF fixture box layout")
	}
	result := avifGainMap{
		primary:       binary.BigEndian.Uint16(pitm[4:]),
		groupID:       binary.BigEndian.Uint32(altr[4:]),
		alternatives:  altr[8:],
		derivedImages: avifTestBox(t, iref[4:], "dimg"),
	}
	if !bytes.Equal(result.alternatives, []byte{0, 0, 0, 2, 0, 0, 0, 2, 0, 0, 0, 1}) ||
		!bytes.Equal(result.derivedImages, []byte{0, 2, 0, 2, 0, 1, 0, 3}) ||
		result.primary != 1 {
		t.Fatalf("expected image 1 and gain map 3 to form derived image 2, got %+v", result)
	}
	items := make(map[uint32]string)
	avifTestBoxes(t, iinf[6:], func(kind string, box []byte) {
		if kind != "infe" || len(box) < 12 || box[0] != 2 {
			t.Fatal("unexpected item entry")
		}
		id := uint32(binary.BigEndian.Uint16(box[4:]))
		if _, exists := items[id]; exists {
			t.Fatalf("duplicate AVIF item ID %d", id)
		}
		itemType := string(box[8:12])
		items[id] = itemType
		if itemType == "Exif" {
			if result.exifID != 0 || id == 0 {
				t.Fatal("expected at most one nonzero EXIF item ID")
			}
			result.exifID = id
		}
	})
	if items[1] != "av01" || items[2] != "tmap" || items[3] != "av01" {
		t.Fatalf("image items changed: %v", items)
	}
	return result
}

func avifTestBox(t *testing.T, data []byte, name string) []byte {
	t.Helper()
	var found []byte
	avifTestBoxes(t, data, func(kind string, box []byte) {
		if kind == name {
			if found != nil {
				t.Fatalf("duplicate %s box", name)
			}
			found = box
		}
	})
	if found == nil {
		t.Fatalf("missing %s box", name)
	}
	return found
}

func avifTestBoxes(t *testing.T, data []byte, visit func(string, []byte)) {
	t.Helper()
	for len(data) != 0 {
		if len(data) < 8 {
			t.Fatal("truncated box header")
		}
		n := binary.BigEndian.Uint32(data)
		if n < 8 || uint64(n) > uint64(len(data)) {
			t.Fatalf("invalid %q box length %d", data[4:8], n)
		}
		visit(string(data[4:8]), data[8:n])
		data = data[n:]
	}
}
