package exiftool

import (
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var pdfFixtureEnd = regexp.MustCompile("startxref[[:space:]]+([0-9]+)[[:space:]]+%%EOF[[:space:]]*$")

// pdfFixtureStreams follows the pinned single-page fixtures' active classic xref.
// With image enabled it additionally resolves /Im0 from the page resources.
// This is not a general PDF reader or a rendering test.
func pdfFixtureStreams(data []byte, image bool) ([2][]byte, error) {
	var out [2][]byte
	type ref struct{ id, gen int }
	type entry struct {
		offset, gen int
		live        bool
	}
	first := pdfFixtureEnd.FindSubmatch(data)
	if first == nil {
		return out, fmt.Errorf("missing final startxref")
	}
	offset, err := strconv.Atoi(string(first[1]))
	if err != nil || offset <= 0 {
		return out, fmt.Errorf("invalid final startxref")
	}
	link := func(dict, key string) (ref, bool) {
		pat := "/" + key + "[[:space:]]+(?:\\[[[:space:]]*)?([0-9]+)[[:space:]]+([0-9]+)[[:space:]]+R\\b"
		m := regexp.MustCompile(pat).FindStringSubmatch(dict)
		if m == nil {
			return ref{}, false
		}
		id, idErr := strconv.Atoi(m[1])
		gen, genErr := strconv.Atoi(m[2])
		return ref{id, gen}, id > 0 && idErr == nil && genErr == nil
	}
	table := map[int]entry{}
	var root ref
	for offset > 0 {
		if offset >= len(data) || !bytes.HasPrefix(data[offset:], []byte("xref")) {
			return out, fmt.Errorf("xref not at %d", offset)
		}
		x := string(data[offset+4:])
		if len(x) == 0 || !strings.ContainsAny(x[:1], "\r\n \t") {
			return out, fmt.Errorf("wrong xref token at %d", offset)
		}
		records, tail, ok := strings.Cut(x, "trailer")
		if !ok {
			return out, fmt.Errorf("xref at %d has no trailer", offset)
		}
		dict, _, ok := strings.Cut(tail, "startxref")
		if !ok {
			return out, fmt.Errorf("unterminated trailer at %d", offset)
		}
		for fields := strings.Fields(records); len(fields) != 0; {
			if len(fields) < 2 {
				return out, fmt.Errorf("incomplete xref range")
			}
			id, idErr := strconv.Atoi(fields[0])
			count, countErr := strconv.Atoi(fields[1])
			fields = fields[2:]
			if idErr != nil || countErr != nil || id < 0 || id > 1024 || count < 1 || count > 1024-id || count > len(fields)/3 {
				return out, fmt.Errorf("invalid xref range")
			}
			for i := 0; i < count; i++ {
				at, atErr := strconv.Atoi(fields[3*i])
				gen, genErr := strconv.Atoi(fields[3*i+1])
				state := fields[3*i+2]
				if atErr != nil || genErr != nil || at < 0 || gen < 0 || (state != "n" && state != "f") {
					return out, fmt.Errorf("invalid xref entry")
				}
				if _, seen := table[id+i]; !seen {
					table[id+i] = entry{at, gen, state == "n"}
				}
			}
			fields = fields[3*count:]
		}
		if root.id == 0 {
			root, _ = link(dict, "Root")
		}
		prev := regexp.MustCompile("/Prev[[:space:]]+([0-9]+)\\b").FindStringSubmatch(dict)
		if prev == nil {
			break
		}
		older, err := strconv.Atoi(prev[1])
		if err != nil || older <= 0 || older >= offset {
			return out, fmt.Errorf("invalid previous xref at %d", offset)
		}
		offset = older
	}
	object := func(r ref) (string, error) {
		e, ok := table[r.id]
		if !ok || r.id <= 0 || !e.live || e.gen != r.gen || e.offset <= 0 || e.offset >= len(data) {
			return "", fmt.Errorf("unresolved PDF reference %v", r)
		}
		head := fmt.Sprintf("^%d[[:space:]]+%d[[:space:]]+obj[[:space:]]+", r.id, r.gen)
		body := string(data[e.offset:])
		prefix := regexp.MustCompile(head).FindString(body)
		if prefix == "" {
			return "", fmt.Errorf("xref does not point at object %v", r)
		}
		body, _, ok = strings.Cut(body[len(prefix):], "endobj")
		if !ok {
			return "", fmt.Errorf("unfinished object %v", r)
		}
		return body, nil
	}
	active := root
	for _, key := range []string{"Pages", "Kids"} {
		body, err := object(active)
		if err != nil {
			return out, err
		}
		next, ok := link(body, key)
		if !ok {
			return out, fmt.Errorf("missing page-chain reference %s", key)
		}
		active = next
	}
	page, err := object(active)
	if err != nil {
		return out, err
	}
	content, ok := link(page, "Contents")
	if !ok {
		return out, fmt.Errorf("missing page Contents reference")
	}
	readStream := func(r ref, jpeg bool) ([]byte, error) {
		stream, err := object(r)
		if err != nil {
			return nil, err
		}
		dict, body, ok := strings.Cut(stream, "stream")
		sizeRef, valid := link(dict, "Length")
		if !ok || !valid {
			return nil, fmt.Errorf("missing stream or indirect length")
		}
		if jpeg && !regexp.MustCompile(`/Filter\s+/DCTDecode\b`).MatchString(dict) {
			return nil, fmt.Errorf("expected a JPEG image stream")
		}
		rawSize, err := object(sizeRef)
		if err != nil {
			return nil, err
		}
		size, err := strconv.Atoi(strings.TrimSpace(rawSize))
		switch {
		case strings.HasPrefix(body, "\r\n"):
			body = body[2:]
		case strings.HasPrefix(body, "\n"), strings.HasPrefix(body, "\r"):
			body = body[1:]
		default:
			return nil, fmt.Errorf("missing stream line ending")
		}
		if err != nil || size < 1 || size > len(body) || strings.TrimSpace(body[size:]) != "endstream" {
			return nil, fmt.Errorf("invalid stream length")
		}
		return []byte(body[:size]), nil
	}
	out[0], err = readStream(content, false)
	if err != nil || !image {
		return out, err
	}
	// Match the inline Resources/XObject dictionary, not the duplicate
	// /Im0 inside Photoshop's /PieceInfo later in this fixture.
	res := regexp.MustCompile(`/Resources\s*<<\s*/XObject\s*<<\s*([^>]+)>>`).FindStringSubmatch(page)
	if res == nil {
		return out, fmt.Errorf("missing inline page XObject resources")
	}
	picture, ok := link(res[1], "Im0")
	if !ok {
		return out, fmt.Errorf("missing active /Im0 resource")
	}
	out[1], err = readStream(picture, true)
	return out, err
}

func pdfFixturePage(data []byte) ([]byte, error) {
	streams, err := pdfFixtureStreams(data, false)
	return streams[0], err
}

func TestUpstreamPDFConsecutiveMetadataRevisions(t *testing.T) {
	// ExifTool 13.69, t/PDF.t cases 14–21 use each output as the next input.
	src := filepath.Join("testdata", "PDF2.pdf")
	input := fixtureBytes(t, src)
	expectedPage, err := pdfFixturePage(input)
	if err != nil || len(expectedPage) != 77 {
		t.Fatalf("original PDF page: %d bytes, %v", len(expectedPage), err)
	}
	const info, xmp = "PDF:Author", "XMP-pdf:Author"
	check := func(path, wantInfo, wantXMP string) {
		t.Helper()
		stored, err := pdfFixturePage(fixtureBytes(t, path))
		if err != nil || !bytes.Equal(stored, expectedPage) {
			t.Fatalf("%s: active page stream changed: %v", filepath.Base(path), err)
		}
		doc := read(t, path, ReadOptions{})
		expectFixtureTag(t, doc, "PageCount", "1")
		for _, v := range [][2]string{{info, wantInfo}, {xmp, wantXMP}} {
			if v[1] == "" {
				if _, ok := doc.Get(v[0]); ok {
					t.Errorf("%s: %s should be absent", filepath.Base(path), v[0])
				}
			} else {
				expectFixtureTag(t, doc, v[0], v[1])
			}
		}
	}
	check(src, "", "")
	dir, prev, revised := t.TempDir(), src, ""
	for i, step := range []struct {
		edits             []Edit
		wantInfo, wantXMP string
	}{
		{[]Edit{Set(xmp, "him")}, "", "him"},
		{[]Edit{Set(info, "her")}, "her", "him"},
		{[]Edit{Delete("XMP:all"), Delete("PDF:all")}, "", ""},
		{[]Edit{Delete("XMP:all"), Delete("PDF:all")}, "", ""},
		{[]Edit{Set(info, "it")}, "it", ""},
		{[]Edit{Set(xmp, "thing")}, "it", "thing"},
		{[]Edit{Delete("all")}, "", ""},
	} {
		dst := filepath.Join(dir, fmt.Sprintf("%02d.pdf", i+14))
		prior := fixtureBytes(t, prev)
		res, err := testEngine.WriteFile(t.Context(), prev, dst, step.edits, WriteOptions{})
		if err != nil {
			t.Fatalf("%s: WriteFile: %v", filepath.Base(dst), err)
		}
		next := fixtureBytes(t, dst)
		if !res.Changed && !bytes.Equal(prior, next) {
			t.Fatalf("%s: unchanged WriteFile did not copy the source exactly", filepath.Base(dst))
		}
		if !bytes.Equal(fixtureBytes(t, prev), prior) {
			t.Fatalf("%s changed the previous PDF", filepath.Base(dst))
		}
		check(dst, step.wantInfo, step.wantXMP)
		if !bytes.Equal(next, input) {
			revised = dst
		}
		prev = dst
	}
	if revised == "" {
		t.Fatal("no incremental revision to roll back")
	}
	rolled := filepath.Join(dir, "21.pdf")
	writeFixture(t, revised, rolled, Delete("PDF-update:all"))
	if !bytes.Equal(fixtureBytes(t, rolled), input) || !bytes.Equal(fixtureBytes(t, src), input) {
		t.Fatal("rollback or original input differs from the original PDF bytes")
	}
}

func TestUpstreamPDFKeywordRevisionsPreserveEmbeddedJPEG(t *testing.T) {
	// ExifTool 13.69 t/PDF.t cases 5–13; seed the two Creator fields
	// from case 4 without its unrelated date shift.
	const (
		infoCreator = "PDF:Creator"
		xmpCreator  = "XMP-dc:Creator"
		author      = "XMP-pdf:Author"
		keywords    = "PDF:Keywords"
		apple       = "PDF:AppleKeywords"
	)
	src := filepath.Join("testdata", "corpus", "PDF.pdf")
	input := fixtureBytes(t, src)
	original, err := pdfFixtureStreams(input, true)
	if err != nil || len(original[0]) != 32 || len(original[1]) != 501 ||
		!bytes.HasPrefix(original[1], []byte{0xff, 0xd8}) {
		t.Fatalf("unexpected PDF fixture streams: %d/%d bytes, %v", len(original[0]), len(original[1]), err)
	}
	dir := t.TempDir()
	checkStreams := func(path string) {
		t.Helper()
		got, err := pdfFixtureStreams(fixtureBytes(t, path), true)
		if err != nil || !bytes.Equal(got[0], original[0]) || !bytes.Equal(got[1], original[1]) {
			t.Fatalf("%s: active instructions or JPEG changed: %v", filepath.Base(path), err)
		}
	}
	seed := filepath.Join(dir, "04.pdf")
	writeFixture(t, src, seed, Set(infoCreator, "me"), Set(xmpCreator, "you"))
	checkStreams(seed)
	expectFixtureTag(t, read(t, seed, ReadOptions{}), infoCreator, "me")
	first, added, remove, last := []string{"one", "two"}, []string{"one", "two", "another one"}, []string{"one", "another one"}, []string{"four", "five"}
	prev := seed
	for i, step := range []struct {
		edits          []Edit
		creator, name  string
		keywords, aapl []string
	}{
		{[]Edit{Delete("PDF:all")}, "you", "", nil, nil},
		{[]Edit{Set(author, "them")}, "you", "them", nil, nil},
		{[]Edit{Set(keywords, first), Set(apple, []string{"three", "four"})}, "you", "them", first, []string{"three", "four"}},
		{[]Edit{Delete("XMP:all")}, "", "", first, []string{"three", "four"}},
		{[]Edit{Add(keywords, "another one"), Remove(apple, "three")}, "", "", added, []string{"four"}},
		{[]Edit{Set(author, "us")}, "", "us", added, []string{"four"}},
		{[]Edit{Remove(keywords, "two"), Add(apple, "five")}, "", "us", remove, last},
		{[]Edit{Delete("XMP:all")}, "", "", remove, last},
	} {
		dst := filepath.Join(dir, fmt.Sprintf("%02d.pdf", i+5))
		prior := fixtureBytes(t, prev)
		writeFixture(t, prev, dst, step.edits...)
		if !bytes.Equal(fixtureBytes(t, prev), prior) {
			t.Fatalf("%s: changed previous revision", filepath.Base(dst))
		}
		checkStreams(dst)
		doc := read(t, dst, ReadOptions{})
		for _, v := range []struct {
			tag  string
			want []string
		}{
			{infoCreator, nil},
			{xmpCreator, pdfFixtureWant(step.creator)},
			{author, pdfFixtureWant(step.name)},
			{keywords, step.keywords},
			{apple, step.aapl},
		} {
			tag, ok := doc.Get(v.tag)
			if ok != (v.want != nil) || (ok && !slices.Equal(tag.Strings(), v.want)) {
				t.Fatalf("%s: %s present=%t values=%q, want %q", filepath.Base(dst), v.tag, ok, tag.Strings(), v.want)
			}
		}
		prev = dst
	}
	rolled := filepath.Join(dir, "13.pdf")
	writeFixture(t, prev, rolled, Delete("PDF-update:all"))
	if !bytes.Equal(fixtureBytes(t, rolled), input) || !bytes.Equal(fixtureBytes(t, src), input) {
		t.Fatal("rollback or original input differs from the original PDF bytes")
	}
}

func pdfFixtureWant(value string) []string {
	if value == "" {
		return nil
	}
	return []string{value}
}
