package exiftool

import (
	"bytes"
	"path/filepath"
	"testing"
)

func TestUpstreamExtendedXMPAuthorPreservesPixels(t *testing.T) {
	// ExifTool 13.69, t/XMP.t cases 29 (rewrite) and 42 (read).
	// The writer may collapse the small extended packet into standard XMP.
	src := corpusPath("ExtendedXMP.jpg")
	original := fixtureBytes(t, src)
	if !bytes.Contains(original, []byte("http://ns.adobe.com/xmp/extension/\x00")) {
		t.Fatal("fixture does not contain the extended XMP signature")
	}

	const author = "XMP-pdf:Author"
	check := func(path, wantAuthor string) {
		t.Helper()
		doc := read(t, path, ReadOptions{})
		expectFixtureTag(t, doc, "FileType", "JPEG")
		if wantAuthor == "" {
			if _, ok := doc.Get(author); ok {
				t.Fatalf("%s still present after deletion", author)
			}
		} else {
			expectFixtureTag(t, doc, author, wantAuthor)
		}
		expectFixtureTag(t, doc, "XMP-pdf:Title", "PDF Title")
		expectFixtureTag(t, doc, "XMP-pdf:Creator", "Guess Who")
		expectFixtureTag(t, doc, "XMP-pdf:Producer", "Just ExifTool again")
		checkDecodedImage(t, original, fixtureBytes(t, path))
	}
	check(src, "PhilToo")

	dir := t.TempDir()
	edited := filepath.Join(dir, "edited.jpg")
	writeFixture(t, src, edited, Set(author, "Test"))
	check(edited, "Test")

	deleted := filepath.Join(dir, "deleted.jpg")
	writeFixture(t, edited, deleted, Delete(author))
	check(deleted, "")

	restored := filepath.Join(dir, "restored.jpg")
	writeFixture(t, deleted, restored, Set(author, "PhilToo"))
	check(restored, "PhilToo")
	check(edited, "Test")
	check(deleted, "")

	if !bytes.Equal(fixtureBytes(t, src), original) {
		t.Fatal("copy writes changed the source JPEG")
	}
}
