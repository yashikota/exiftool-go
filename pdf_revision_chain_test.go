package exiftool

import (
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var pdfFixtureEnd = regexp.MustCompile("startxref[[:space:]]+([0-9]+)[[:space:]]+%%EOF[[:space:]]*$")

// pdfFixturePage follows the active classic xref chain of the single-page
// upstream PDF2 fixture. It is not a general PDF reader or a rendering test.
func pdfFixturePage(data []byte) ([]byte, error) {
	type ref struct{ id, gen int }
	type entry struct {
		offset, gen int
		live        bool
	}
	first := pdfFixtureEnd.FindSubmatch(data)
	if first == nil {
		return nil, fmt.Errorf("missing final startxref")
	}
	offset, err := strconv.Atoi(string(first[1]))
	if err != nil || offset <= 0 {
		return nil, fmt.Errorf("invalid final startxref")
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
			return nil, fmt.Errorf("xref not at %d", offset)
		}
		x := string(data[offset+4:])
		if len(x) == 0 || !strings.ContainsAny(x[:1], "\r\n \t") {
			return nil, fmt.Errorf("wrong xref token at %d", offset)
		}
		records, tail, ok := strings.Cut(x, "trailer")
		if !ok {
			return nil, fmt.Errorf("xref at %d has no trailer", offset)
		}
		dict, _, ok := strings.Cut(tail, "startxref")
		if !ok {
			return nil, fmt.Errorf("unterminated trailer at %d", offset)
		}
		for fields := strings.Fields(records); len(fields) != 0; {
			if len(fields) < 2 {
				return nil, fmt.Errorf("incomplete xref range")
			}
			id, idErr := strconv.Atoi(fields[0])
			count, countErr := strconv.Atoi(fields[1])
			fields = fields[2:]
			if idErr != nil || countErr != nil || id < 0 || id > 1024 || count < 1 || count > 1024-id || count > len(fields)/3 {
				return nil, fmt.Errorf("invalid xref range")
			}
			for i := 0; i < count; i++ {
				at, atErr := strconv.Atoi(fields[3*i])
				gen, genErr := strconv.Atoi(fields[3*i+1])
				state := fields[3*i+2]
				if atErr != nil || genErr != nil || at < 0 || gen < 0 || (state != "n" && state != "f") {
					return nil, fmt.Errorf("invalid xref entry")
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
			return nil, fmt.Errorf("invalid previous xref at %d", offset)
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
	for _, key := range []string{"Pages", "Kids", "Contents"} {
		body, err := object(active)
		if err != nil {
			return nil, err
		}
		next, ok := link(body, key)
		if !ok {
			return nil, fmt.Errorf("missing page-chain reference %s", key)
		}
		active = next
	}
	stream, err := object(active)
	if err != nil {
		return nil, err
	}
	dict, body, ok := strings.Cut(stream, "stream")
	sizeRef, valid := link(dict, "Length")
	if !ok || !valid {
		return nil, fmt.Errorf("missing page stream or indirect length")
	}
	rawSize, err := object(sizeRef)
	if err != nil {
		return nil, err
	}
	size, err := strconv.Atoi(strings.TrimSpace(rawSize))
	body = strings.TrimPrefix(body, "\r")
	if err != nil || size < 1 || !strings.HasPrefix(body, "\n") || size > len(body)-1 {
		return nil, fmt.Errorf("invalid page stream length")
	}
	if strings.TrimSpace(body[1+size:]) != "endstream" {
		return nil, fmt.Errorf("page stream length misses endstream")
	}
	return []byte(body[1 : 1+size]), nil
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
