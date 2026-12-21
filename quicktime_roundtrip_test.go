package exiftool

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// Adapt ExifTool's QuickTime.t (tests 18–22). The upstream MOV fixture
// contains metadata but no media samples, so test group identity, not playback.
func TestUpstreamQuickTimeTagGroups(t *testing.T) {
	dir := t.TempDir()
	src := corpusPath("QuickTime.mov")
	groupTags := []string{"Keys:Title", "ItemList:Title", "UserData:Title"}
	trackTags := []string{"VideoKeys:LensModel", "AudioKeys:Treble"}

	check := func(t *testing.T, path string, names []string) {
		t.Helper()
		doc := read(t, path, ReadOptions{Raw: true})
		for i, key := range groupTags {
			if names[i] == "" {
				if _, present := doc.Get(key); present {
					t.Fatalf("%s remains after deletion", key)
				}
			} else {
				expectFixtureTag(t, doc, key, names[i])
			}
		}
		expectFixtureTag(t, doc, trackTags[0], "test lens")
		expectFixtureTag(t, doc, trackTags[1], "50")
	}
	written := filepath.Join(dir, "groups.mov")
	writeFixture(t, src, written,
		Set(groupTags[0], "Key title"), Set(groupTags[1], "Item title"), Set(groupTags[2], "User title"),
		Set(trackTags[0], "test lens"), Set(trackTags[1], "50"))
	check(t, written, []string{"Key title", "Item title", "User title"})

	t.Run("edit_only_item_list", func(t *testing.T) {
		dst := filepath.Join(dir, "edited.mov")
		writeFixture(t, written, dst, Set("ItemList:Title", "Edited item"))
		check(t, dst, []string{"Key title", "Edited item", "User title"})
	})
	t.Run("delete_only_keys", func(t *testing.T) {
		dst := filepath.Join(dir, "deleted.mov")
		writeFixture(t, written, dst, Delete("Keys:Title"))
		check(t, dst, []string{"", "Item title", "User title"})
	})
}

// Adapt the HEIC transitions in QuickTime.t (tests 11–13). Check dimensions
// and metadata group semantics without claiming this tiny fixture can render.
func TestUpstreamHEICMetadataTransitions(t *testing.T) {
	dir := t.TempDir()
	src := corpusPath("QuickTime.heic")
	before := read(t, src, ReadOptions{Raw: true})
	extent := get(t, before, "ImageSpatialExtent").String()
	primary := get(t, before, "PrimaryItemReference").String()
	checked := func(path string) *Document {
		t.Helper()
		doc := read(t, path, ReadOptions{Raw: true})
		expectFixtureTag(t, doc, "FileType", "HEIF")
		expectFixtureTag(t, doc, "ImageSpatialExtent", extent)
		expectFixtureTag(t, doc, "PrimaryItemReference", primary)
		return doc
	}

	xmp := filepath.Join(dir, "xmp.heic")
	writeFixture(t, src, xmp, Set("XMP-dc:Title", "A title"))
	expectFixtureTag(t, checked(xmp), "XMP-dc:Title", "A title")

	exif := filepath.Join(dir, "exif.heic")
	writeFixture(t, xmp, exif, Delete("XMP:all"), Set("EXIF:Artist", "An artist"))
	doc := checked(exif)
	if _, present := doc.Get("XMP-dc:Title"); present {
		t.Fatal("removed XMP title is still present")
	}
	expectFixtureTag(t, doc, "EXIF:Artist", "An artist")

	rebuilt := filepath.Join(dir, "rebuilt.heic")
	subjects := []string{"First subject", "Second subject"}
	writeFixture(t, exif, rebuilt,
		Delete("EXIF:all"), Set("EXIF:UserComment", "A comment"), Set("XMP-dc:Subject", subjects))
	doc = checked(rebuilt)
	if _, present := doc.Get("EXIF:Artist"); present {
		t.Fatal("old EXIF Artist survived the rebuild")
	}
	expectFixtureTag(t, doc, "EXIF:UserComment", "A comment")
	if got := get(t, doc, "XMP-dc:Subject").Strings(); !slices.Equal(got, subjects) {
		t.Fatalf("XMP Subject = %q, want %q", got, subjects)
	}
}

func TestQuickTimeKeepsAudioVideoAfterMetadataWrite(t *testing.T) {
	src := filepath.Join("testdata", "generated-av.mov")
	before := quickTimeMedia(t, src)
	dst := filepath.Join(t.TempDir(), "edited.mov")
	writeFixture(t, src, dst, Set("Keys:Title", "Still the same video"))
	expectFixtureTag(t, read(t, dst, ReadOptions{}), "Keys:Title", "Still the same video")
	after := quickTimeMedia(t, dst)
	if !bytes.Equal(before.payload, after.payload) {
		t.Fatal("MOV audio and video payload bytes changed")
	}
	if !reflect.DeepEqual(before.tables, after.tables) {
		t.Fatal("MOV sample tables, media times or media-relative chunk offsets changed")
	}
}

type quickTimeTestMedia struct {
	payload []byte
	tables  map[string]map[string][]byte
}

// Only used with the generated fixture: one mdat and two nonfragmented tracks
// with 32-bit chunk offsets. ExifTool may move mdat, so offsets are normalized
// to its payload start before comparison.
func quickTimeMedia(t *testing.T, path string) quickTimeTestMedia {
	t.Helper()
	data := fixtureBytes(t, path)
	var media quickTimeTestMedia
	var offset, mediaStart uint64
	avifTestBoxes(t, data, func(kind string, box []byte) {
		if kind == "mdat" {
			if media.payload != nil || len(box) == 0 {
				t.Fatal("expected one nonempty MOV media-data box")
			}
			media.payload = box
			mediaStart = offset + 8
		}
		offset += 8 + uint64(len(box))
	})
	if media.payload == nil {
		t.Fatal("missing MOV media payload")
	}

	media.tables = make(map[string]map[string][]byte)
	avifTestBoxes(t, avifTestBox(t, data, "moov"), func(kind string, box []byte) {
		if kind != "trak" {
			return
		}
		mdia := avifTestBox(t, box, "mdia")
		handler := avifTestBox(t, mdia, "hdlr")
		if len(handler) < 12 {
			t.Fatal("truncated track handler")
		}
		track := string(handler[8:12])
		if media.tables[track] != nil {
			t.Fatalf("duplicate %s track", track)
		}
		stbl := avifTestBox(t, avifTestBox(t, mdia, "minf"), "stbl")
		tables := map[string][]byte{"mdhd": avifTestBox(t, mdia, "mdhd")}
		avifTestBoxes(t, stbl, func(name string, body []byte) {
			if _, exists := tables[name]; exists {
				t.Fatalf("duplicate %s sample table in %s", name, track)
			}
			tables[name] = body
		})
		stsz := tables["stsz"]
		stco := tables["stco"]
		if len(stsz) < 12 || binary.BigEndian.Uint32(stsz[8:]) == 0 ||
			len(stco) < 12 || uint64(binary.BigEndian.Uint32(stco[4:]))*4+8 != uint64(len(stco)) {
			t.Fatalf("%s track has no valid samples or chunk offsets", track)
		}
		stco = bytes.Clone(stco)
		for entry := 8; entry < len(stco); entry += 4 {
			at := uint64(binary.BigEndian.Uint32(stco[entry:]))
			if at < mediaStart || at-mediaStart >= uint64(len(media.payload)) {
				t.Fatalf("%s track chunk offset %d is outside the media payload", track, at)
			}
			binary.BigEndian.PutUint32(stco[entry:], uint32(at-mediaStart))
		}
		tables["stco"] = stco
		if !hasQuickTimeDataTables(tables) {
			t.Fatalf("%s track is missing essential sample tables", track)
		}
		media.tables[track] = tables
	})
	if len(media.tables) != 2 || media.tables["vide"] == nil || media.tables["soun"] == nil {
		t.Fatal("expected nonempty video and audio tracks")
	}
	return media
}

func hasQuickTimeDataTables(tables map[string][]byte) bool {
	for _, name := range []string{"stsd", "stts", "stsc"} {
		if len(tables[name]) < 8 || binary.BigEndian.Uint32(tables[name][4:]) == 0 {
			return false
		}
	}
	return true
}
