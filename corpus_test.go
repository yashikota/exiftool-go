package exiftool

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// corpus lists the files in testdata/corpus, which come from ExifTool's
// own test suite (see testdata/corpus/README.md).
var corpus = []struct {
	name     string
	fileType string
	writable bool
}{
	{"CanonRaw.cr3", "CR3", true},
	{"DNG.dng", "DNG", true},
	{"ExifTool.jpg", "JPEG", true},
	{"ExifTool.tif", "TIFF", true},
	{"ExtendedXMP.jpg", "JPEG", true},
	{"FLAC.flac", "FLAC", false},
	{"GIF.gif", "GIF", true},
	{"GPS.jpg", "JPEG", true},
	{"IPTC.jpg", "JPEG", true},
	// Its metadata is Brotli-compressed, which needs IO::Uncompress::Brotli.
	{"JXL2.jxl", "JXL", false},
	{"MP3.mp3", "MP3", false},
	{"MWG.jpg", "JPEG", true},
	{"Nikon.nef", "NEF", true},
	{"PDF.pdf", "PDF", true},
	{"Photoshop.psd", "PSD", true},
	{"PNG.png", "PNG", true},
	{"QuickTime.heic", "HEIF", true},
	{"QuickTime.m4a", "M4A", true},
	{"QuickTime.mov", "MOV", true},
	{"RIFF.webp", "Extended WEBP", true},
	{"XMP.jpg", "JPEG", true},
	{"XMP.xmp", "XMP", true},
}

func corpusPath(name string) string { return filepath.Join("testdata", "corpus", name) }

func TestCorpusIsIntact(t *testing.T) {
	sums, err := os.ReadFile(corpusPath("SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	listed := 0
	for line := range strings.Lines(string(sums)) {
		want, name, ok := strings.Cut(strings.TrimSpace(line), "  ")
		if !ok {
			continue
		}
		listed++
		data, err := os.ReadFile(corpusPath(name))
		if err != nil {
			t.Error(err)
			continue
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("%s: sha256 %s, want %s", name, got, want)
		}
	}
	if listed != len(corpus) {
		t.Errorf("SHA256SUMS lists %d files, corpus has %d", listed, len(corpus))
	}
}

func TestCorpusReadWrite(t *testing.T) {
	for _, c := range corpus {
		t.Run(c.name, func(t *testing.T) {
			doc := read(t, corpusPath(c.name), ReadOptions{})
			if got := get(t, doc, "FileType").String(); got != c.fileType {
				t.Errorf("FileType = %q, want %s", got, c.fileType)
			}
			if len(doc.Tags) < 10 {
				t.Errorf("only %d tags", len(doc.Tags))
			}

			src := copyTestdata(t, filepath.Join("corpus", c.name), c.name)
			dst := filepath.Join(filepath.Dir(src), "out"+filepath.Ext(c.name))
			// The test files are truncated, as in ExifTool's own tests.
			opts := WriteOptions{APIOptions: map[string]any{"IgnoreMinorErrors": 1}}
			original := fixtureBytes(t, src)
			edits := []Edit{Set("XMP-dc:Title", "コーパス")}
			res, err := testEngine.WriteFile(context.Background(), src, dst, edits, opts)
			if !bytes.Equal(original, fixtureBytes(t, src)) {
				t.Fatal("WriteFile changed the source")
			}
			if !c.writable {
				// These upstream fixtures are read-only or require a module
				// absent from our bundled Perl. A successful no-op must copy
				// all bytes; an error must leave the destination unpublished.
				if err == nil {
					if res.Changed || !bytes.Equal(original, fixtureBytes(t, dst)) {
						t.Fatal("unsupported write did not produce an exact no-op copy")
					}
				} else if _, statErr := os.Lstat(dst); !os.IsNotExist(statErr) {
					t.Fatalf("failed write published a destination: %v", statErr)
				}

				// UpdateFile must not replace the original on either path.
				before, statErr := os.Stat(src)
				if statErr != nil {
					t.Fatal(statErr)
				}
				res, err = testEngine.UpdateFile(context.Background(), src, edits, opts)
				after, statErr := os.Stat(src)
				if statErr != nil {
					t.Fatal(statErr)
				}
				if (err == nil && res.Changed) || !os.SameFile(before, after) ||
					!before.ModTime().Equal(after.ModTime()) ||
					!bytes.Equal(original, fixtureBytes(t, src)) {
					t.Fatal("unsupported in-place update changed the source")
				}
				return
			}
			if err != nil || !res.Changed {
				t.Fatalf("WriteFile = %+v, %v", res, err)
			}
			out := read(t, dst, ReadOptions{})
			if got := get(t, out, "XMP-dc:Title").String(); got != "コーパス" {
				t.Errorf("Title = %q", got)
			}
			if got := get(t, out, "FileType").String(); got != c.fileType {
				t.Errorf("FileType after write = %q", got)
			}
			assertOtherTagsUnchanged(t, doc, out)
		})
	}
}

// preferredTags returns one tag per group:name, the preferred one.
func preferredTags(doc *Document) map[string]Tag {
	out := map[string]Tag{}
	for _, tag := range doc.Tags {
		key := tag.Group1 + ":" + tag.Name
		if _, seen := out[key]; !seen || tag.Key == tag.Name {
			out[key] = tag
		}
	}
	return out
}

// assertOtherTagsUnchanged checks that writing changed only the title
// (and the dates ExifTool refreshes on write), nothing else.
func assertOtherTagsUnchanged(t *testing.T, before, after *Document) {
	t.Helper()
	// ExifTool rewrites the toolkit string, shifts data offsets, folds
	// extended XMP into the main packet, and refreshes modification
	// dates when it writes.
	skip := func(tag Tag) bool {
		return tag.Group1 == "System" ||
			strings.Contains(tag.Name, "Title") ||
			strings.Contains(tag.Name, "ModifyDate") ||
			tag.Name == "XMPToolkit" ||
			tag.Name == "HasExtendedXMP" ||
			strings.HasSuffix(tag.Name, "Offset") ||
			strings.HasSuffix(tag.Name, "Offsets") ||
			strings.HasSuffix(tag.Name, "Start")
	}
	b, a := preferredTags(before), preferredTags(after)
	for key, bt := range b {
		if skip(bt) {
			continue
		}
		at, ok := a[key]
		if !ok {
			t.Errorf("%s: lost on write", key)
			continue
		}
		if !reflect.DeepEqual(bt.Value, at.Value) {
			t.Errorf("%s: before %q, after write %q", key, bt.Value, at.Value)
		}
	}
	for key, at := range a {
		if _, ok := b[key]; !ok && !skip(at) {
			t.Errorf("%s: appeared on write: %q", key, at.Value)
		}
	}
}

// TestDifferentialNativeAPI runs the same bridge under a native Perl
// with the native ExifTool library and compares the wire responses
// exactly: no CLI representation differences are absorbed.
// EXIFTOOL_NATIVE_LIB is the lib directory holding Image/ExifTool.pm.
func TestDifferentialNativeAPI(t *testing.T) {
	lib := os.Getenv("EXIFTOOL_NATIVE_LIB")
	if lib == "" {
		t.Skip("EXIFTOOL_NATIVE_LIB not set")
	}
	perl := os.Getenv("EXIFTOOL_PERL")
	if perl == "" {
		perl = "perl"
	}
	bridgeAbs, err := filepath.Abs("bridge.pl")
	if err != nil {
		t.Fatal(err)
	}
	harnessAbs, err := filepath.Abs(filepath.Join("testdata", "native_bridge.pl"))
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range corpus {
		t.Run(c.name, func(t *testing.T) {
			nativeAbs, _ := filepath.Abs(corpusPath(c.name))
			reqFor := func(path string) map[string]any {
				return map[string]any{
					"op": "read", "path": path, "tags": []string{}, "exclude": []string{},
					"raw": false, "binary": false, "struct": false, "options": map[string]any{},
				}
			}
			data, _ := json.Marshal(reqFor(nativeAbs))
			reqFile := filepath.Join(t.TempDir(), "request.json")
			if err := os.WriteFile(reqFile, data, 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(perl, harnessAbs, reqFile)
			cmd.Env = append(os.Environ(), "EXIFTOOL_NATIVE_LIB="+lib, "BRIDGE_PL="+bridgeAbs)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("native bridge: %v", err)
			}
			var nativeResp any
			if err := json.Unmarshal(out, &nativeResp); err != nil {
				t.Fatalf("native response: %v (%s)", err, out)
			}
			if m, ok := nativeResp.(map[string]any); ok {
				if res, ok := m["result"]; ok {
					nativeResp = res // s.call already unwraps the result
				}
			}

			guestPath := ioMount + "/in/" + guestName(nativeAbs)
			var wasmResp any
			err = testEngine.run(context.Background(), func(s *session) error {
				s.fs.bind("in/"+guestName(nativeAbs), nativeAbs, false)
				return s.call(context.Background(), reqFor(guestPath), &wasmResp)
			})
			if err != nil {
				t.Fatal(err)
			}

			nativeResp = normalizeWire(nativeResp, nativeAbs, guestPath)
			wasmResp = normalizeWire(wasmResp, nativeAbs, guestPath)
			if !reflect.DeepEqual(nativeResp, wasmResp) {
				for _, d := range wireDiff(nativeResp, wasmResp) {
					t.Error(d)
				}
			}
		})
	}
}

// wireDiff describes the first differences between two bridge responses.
func wireDiff(native, wasm any) []string {
	tagsOf := func(v any) ([]any, map[string]any) {
		m, _ := v.(map[string]any)
		if res, ok := m["result"].(map[string]any); ok {
			m = res
		}
		tags, _ := m["tags"].([]any)
		byKey := map[string]any{}
		for _, e := range tags {
			if em, ok := e.(map[string]any); ok {
				byKey[fmt.Sprint(em["key"])] = em["value"]
			}
		}
		return tags, byKey
	}
	nt, nm := tagsOf(native)
	wt, wm := tagsOf(wasm)
	var out []string
	if len(nt) != len(wt) {
		out = append(out, fmt.Sprintf("tag count: native %d, wasm %d", len(nt), len(wt)))
	}
	for k, nv := range nm {
		wv, ok := wm[k]
		if !ok {
			out = append(out, k+": wasm only missing")
		} else if !reflect.DeepEqual(nv, wv) {
			out = append(out, fmt.Sprintf("%s: native %#v, wasm %#v", k, nv, wv))
		}
	}
	for k := range wm {
		if _, ok := nm[k]; !ok {
			out = append(out, k+": wasm only")
		}
	}
	if len(out) == 0 {
		out = append(out, fmt.Sprintf("responses differ elsewhere: native %#v, wasm %#v", native, wasm))
	}
	return out
}

// normalizeWire drops System tags (host file facts differ by
// construction) and replaces file paths with a placeholder.
func normalizeWire(v any, nativeAbs, guestPath string) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = normalizeWire(v[i], nativeAbs, guestPath)
		}
		return v
	case map[string]any:
		if tags, ok := v["tags"].([]any); ok {
			kept := tags[:0]
			for _, e := range tags {
				if m, ok := e.(map[string]any); ok && m["group1"] == "System" {
					continue
				}
				kept = append(kept, e)
			}
			// Composite tags are appended in an order that can vary;
			// compare by key.
			sort.SliceStable(kept, func(i, j int) bool {
				ki, _ := kept[i].(map[string]any)["key"].(string)
				kj, _ := kept[j].(map[string]any)["key"].(string)
				return ki < kj
			})
			v["tags"] = kept
		}
		for k := range v {
			v[k] = normalizeWire(v[k], nativeAbs, guestPath)
		}
		return v
	case string:
		s := strings.ReplaceAll(v, nativeAbs, "$FILE")
		s = strings.ReplaceAll(s, filepath.ToSlash(nativeAbs), "$FILE")
		s = strings.ReplaceAll(s, guestPath, "$FILE")
		return normDate(s) // native prints local time, the guest UTC
	default:
		return v
	}
}

// TestDifferential compares ReadFile with the native ExifTool of the same
// version, to catch anything the WebAssembly build or the bridge changes.
// It runs when EXIFTOOL_NATIVE is the path of the exiftool script of a
// native ExifTool distribution, run with "perl" or EXIFTOOL_PERL.
func TestDifferential(t *testing.T) {
	script := os.Getenv("EXIFTOOL_NATIVE")
	if script == "" {
		t.Skip("EXIFTOOL_NATIVE not set")
	}
	perl := os.Getenv("EXIFTOOL_PERL")
	if perl == "" {
		perl = "perl"
	}
	version, err := exec.Command(perl, script, "-ver").Output()
	if err != nil {
		t.Fatal(err)
	}
	if v := strings.TrimSpace(string(version)); v != testEngine.Version() {
		t.Fatalf("native ExifTool %s, bundled %s", v, testEngine.Version())
	}

	files := []string{filepath.Join("testdata", "test.jpg"), filepath.Join("testdata", "test.pdf")}
	for _, c := range corpus {
		files = append(files, corpusPath(c.name))
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			out, err := exec.Command(perl, script, "-j", "-a", "-G1", "-s", file).Output()
			if err != nil && len(out) == 0 {
				t.Fatal(err)
			}
			native, err := orderedJSON(out)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := testEngine.ReadFile(context.Background(), file, ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}

			// The CLI's JSON output is an object: one value per
			// group:name, the preferred tag. Compare the same view,
			// value by value.
			nativeTags := map[string]any{}
			var nativeDiag []string
			for _, kv := range native {
				group, name, _ := strings.Cut(kv.key, ":")
				switch {
				case kv.key == "SourceFile" || group == "System":
					// Paths and file system dates differ by design.
				case group == "ExifTool" && (name == "Warning" || name == "Error"):
					nativeDiag = append(nativeDiag, fmt.Sprint(kv.value))
				default:
					if _, seen := nativeTags[kv.key]; !seen {
						nativeTags[kv.key] = kv.value
					}
				}
			}
			wasmTags := map[string]Tag{}
			for _, tag := range doc.Tags {
				if tag.Group1 == "System" {
					continue
				}
				key := tag.Group1 + ":" + tag.Name
				if _, seen := wasmTags[key]; !seen || tag.Key == tag.Name {
					wasmTags[key] = tag
				}
			}
			for key, want := range nativeTags {
				tag, ok := wasmTags[key]
				if !ok || !equalValue(want, tag.Value) {
					t.Errorf("%s: native %#v, wasm %#v (present %v)", key, want, tag.Value, ok)
				}
			}
			for key, tag := range wasmTags {
				if _, ok := nativeTags[key]; !ok {
					t.Errorf("%s: wasm only: %#v", key, tag.Value)
				}
			}
			diag := append(append([]string{}, doc.Errors...), doc.Warnings...)
			slices.Sort(diag)
			slices.Sort(nativeDiag)
			if !slices.Equal(diag, nativeDiag) {
				t.Errorf("diagnostics %q, native %q", diag, nativeDiag)
			}
		})
	}
}

type keyValue struct {
	key   string
	value any
}

// orderedJSON decodes the single object of exiftool -j output, keeping
// repeated keys.
func orderedJSON(data []byte) ([]keyValue, error) {
	dec := json.NewDecoder(bufio.NewReader(bytes.NewReader(data)))
	dec.UseNumber()
	for _, want := range []json.Delim{'[', '{'} {
		if tok, err := dec.Token(); err != nil || tok != want {
			return nil, fmt.Errorf("unexpected %v (%v)", tok, err)
		}
	}
	var kvs []keyValue
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		kvs = append(kvs, keyValue{tok.(string), v})
	}
	if _, err := dec.Token(); err != nil && err != io.EOF {
		return nil, err
	}
	return kvs, nil
}

// equalValue compares a native CLI JSON value with a library value.
// Representation differences of the CLI are absorbed (JSON numbers and
// booleans, single-item lists written bare, local time zones); values
// themselves are compared exactly, so "00123" != "123" as strings.
func equalValue(native, wasm any) bool {
	if list, isList := native.([]any); isList && len(list) != 1 {
		wl, ok := wasm.([]any)
		if !ok || len(wl) != len(list) {
			return false
		}
		for i := range list {
			if !equalValue(list[i], wl[i]) {
				return false
			}
		}
		return true
	}
	if wl, isList := wasm.([]any); isList && len(wl) == 1 {
		return equalValue(native, wl[0])
	}
	if nl, isList := native.([]any); isList { // len 1: CLI writes it bare
		return equalValue(nl[0], wasm)
	}
	switch n := native.(type) {
	case bool:
		s, ok := wasm.(string)
		return ok && ((n && s == "True") || (!n && s == "False"))
	case json.Number:
		s, ok := wasm.(string)
		return ok && normNumber(n.String()) == normNumber(normDate(s))
	case string:
		s := strings.TrimPrefix(n, "base64:")
		if b, ok := wasm.(Binary); ok {
			if strings.HasPrefix(s, "(Binary data ") {
				var size int64
				if _, err := fmt.Sscanf(s, "(Binary data %d bytes", &size); err == nil {
					return size == b.Size
				}
			}
			data, err := base64.StdEncoding.DecodeString(s)
			return err == nil && (b.Data == nil || bytes.Equal(data, b.Data)) && int64(len(data)) == b.Size
		}
		ws, ok := wasm.(string)
		return ok && normDate(s) == normDate(ws)
	}
	return false
}

// normDate converts a date/time with a zone offset to UTC: the native CLI
// prints local time, the guest sees UTC.
func normDate(s string) string {
	for _, layout := range []string{"2006:01:02 15:04:05.999999999-07:00", "2006:01:02 15:04:05-07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format("2006:01:02 15:04:05.999999999-07:00")
		}
	}
	return s
}

// normNumber canonicalizes a decimal number's text (72, 72.0 or 72.00).
func normNumber(s string) string {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	s = strings.TrimPrefix(s, "+")
	intPart, fracPart, hasDot := strings.Cut(s, ".")
	if intPart == "" || !isDigits(intPart) || (hasDot && !isDigits(fracPart)) {
		if neg {
			return "-" + s
		}
		return s
	}
	intPart = strings.TrimLeft(intPart, "0")
	if intPart == "" {
		intPart = "0"
	}
	fracPart = strings.TrimRight(fracPart, "0")
	out := intPart
	if fracPart != "" {
		out += "." + fracPart
	}
	if neg && out != "0" {
		out = "-" + out
	}
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
