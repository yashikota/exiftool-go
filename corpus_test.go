package exiftool

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
			res, err := testEngine.WriteFile(context.Background(), src, dst, []Edit{Set("XMP-dc:Title", "コーパス")}, opts)
			if !c.writable {
				if err == nil && res.Changed {
					t.Errorf("write succeeded: %+v", res)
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
		})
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
			// group:name, the preferred tag. Compare the same view.
			nativeTags := map[string]string{}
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
						nativeTags[kv.key] = nativeValue(kv.value)
					}
				}
			}
			wasmTags := map[string]string{}
			for _, tag := range doc.Tags {
				if tag.Group1 == "System" {
					continue
				}
				key := tag.Group1 + ":" + tag.Name
				if _, seen := wasmTags[key]; !seen || tag.Key == tag.Name {
					wasmTags[key] = wasmValue(tag.Value)
				}
			}
			for key, want := range nativeTags {
				if got, ok := wasmTags[key]; !ok || got != want {
					t.Errorf("%s: native %s, wasm %s (present %v)", key, want, got, ok)
				}
			}
			for key, got := range wasmTags {
				if _, ok := nativeTags[key]; !ok {
					t.Errorf("%s: wasm only: %s", key, got)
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

// nativeValue and wasmValue render both sides the same way, absorbing the
// differences in representation that are not differences in value: the
// CLI's JSON numbers and booleans, and single-item lists, which JSON
// represents bare but the library returns as a list.
func nativeValue(v any) string {
	switch v := v.(type) {
	case bool:
		if v {
			return "True" // Perl prints True/False
		}
		return "False"
	case []any:
		if len(v) == 1 {
			return nativeValue(v[0])
		}
		parts := make([]string, len(v))
		for i, e := range v {
			parts[i] = nativeValue(e)
		}
		return "[" + strings.Join(parts, "|") + "]"
	case json.Number:
		return normNumber(v.String())
	case string:
		s := strings.TrimPrefix(v, "base64:")
		if s == "true" {
			return "True"
		}
		if s == "false" {
			return "False"
		}
		return normNumber(normDate(s))
	}
	return fmt.Sprint(v)
}

func wasmValue(v any) string {
	switch v := v.(type) {
	case []any:
		if len(v) == 1 {
			return wasmValue(v[0])
		}
		parts := make([]string, len(v))
		for i, e := range v {
			parts[i] = wasmValue(e)
		}
		return "[" + strings.Join(parts, "|") + "]"
	case Binary:
		return fmt.Sprintf("(Binary data %d bytes, use -b option to extract)", v.Size)
	case string:
		return normNumber(normDate(v))
	}
	return fmt.Sprint(v)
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
