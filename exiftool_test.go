package exiftool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yashikota/exiftool-go/v2/internal/wasmperl"
)

var (
	testEngine *Engine
	cacheDir   = filepath.Join(os.TempDir(), "exiftool-go-test-cache")
)

func TestMain(m *testing.M) {
	var err error
	testEngine, err = New(context.Background(), Config{CacheDir: cacheDir, MaxSessions: 2})
	if err != nil {
		fmt.Fprintln(os.Stderr, "New:", err)
		os.Exit(1)
	}
	code := m.Run()
	if err := testEngine.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "Close:", err)
		code = 1
	}
	os.Exit(code)
}

// copyTestdata copies a testdata file to a new temporary directory.
func copyTestdata(t *testing.T, name, as string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), as)
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return dst
}

func read(t *testing.T, path string, opts ReadOptions) *Document {
	t.Helper()
	doc, err := testEngine.ReadFile(context.Background(), path, opts)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	return doc
}

func get(t *testing.T, doc *Document, query string) Tag {
	t.Helper()
	tag, ok := doc.Get(query)
	if !ok {
		t.Fatalf("%s: tag %s not found", doc.Path, query)
	}
	return tag
}

func update(t *testing.T, path string, edits ...Edit) WriteResult {
	t.Helper()
	res, err := testEngine.UpdateFile(context.Background(), path, edits, WriteOptions{})
	if err != nil {
		t.Fatalf("UpdateFile(%s): %v", path, err)
	}
	return res
}

func TestVersionMatchesManifest(t *testing.T) {
	if got, want := testEngine.Version(), wasmperl.BuildManifest().ExifToolVersion; got == "" || got != want {
		t.Errorf("Version = %q, manifest says %q", got, want)
	}
}

func TestReadBasic(t *testing.T) {
	doc := read(t, filepath.Join("testdata", "test.jpg"), ReadOptions{})
	for query, want := range map[string]string{
		"FileType":        "JPEG",
		"EXIF:Model":      "Canon EOS 40D",
		"IFD0:Make":       "Canon",
		"ExposureTime":    "1/160",
		"File:ImageWidth": "100",
	} {
		if got := get(t, doc, query).String(); got != want {
			t.Errorf("%s = %q, want %q", query, got, want)
		}
	}
	abs, _ := filepath.Abs(filepath.Join("testdata", "test.jpg"))
	if doc.Path != abs || doc.File.Name != "test.jpg" || doc.File.Size == 0 {
		t.Errorf("Path=%q File=%+v", doc.Path, doc.File)
	}
	if got := get(t, doc, "Directory").Value; got != filepath.Dir(abs) {
		t.Errorf("Directory = %v", got)
	}
	if got := get(t, doc, "FilePermissions").String(); got != doc.File.Mode.String() {
		t.Errorf("FilePermissions = %q, want %q", got, doc.File.Mode)
	}
	for _, tag := range doc.Tags {
		if tag.Name == "Error" || tag.Name == "Warning" {
			t.Errorf("diagnostic %s returned as a tag", tag.Key)
		}
	}
	// Duplicates are kept, each with its own group.
	if res := doc.All("XResolution"); len(res) < 2 {
		t.Errorf("All(XResolution) = %v", res)
	}
	if tag := get(t, doc, "XResolution"); tag.Key != "XResolution" {
		t.Errorf("Get returned %s, want the preferred tag", tag.Key)
	}
}

// Errors must not depend on which tags were requested.
func TestReadErrorsAreReportedWithTagSelection(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.txt")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, opts := range []ReadOptions{{}, {Tags: []string{"Title"}}, {Exclude: []string{"Error"}}} {
		doc, err := testEngine.ReadFile(context.Background(), empty, opts)
		var ee *Error
		if !errors.As(err, &ee) || !errors.Is(err, ErrExifTool) {
			t.Fatalf("%+v: err = %v, want *Error", opts, err)
		}
		if doc == nil || len(doc.Errors) == 0 || !strings.Contains(ee.Error(), "empty") {
			t.Errorf("%+v: doc=%+v err=%v", opts, doc, err)
		}
	}
}

func TestReadMissingFile(t *testing.T) {
	_, err := testEngine.ReadFile(context.Background(), filepath.Join(t.TempDir(), "nope.jpg"), ReadOptions{})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want fs.ErrNotExist", err)
	}
}

// The file is read in place under its own name, so the extension still
// drives format detection.
func TestReadUsesRealFileName(t *testing.T) {
	csv := filepath.Join(t.TempDir(), "data.csv")
	if err := os.WriteFile(csv, []byte("Name,Value\nExample,42\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	doc := read(t, csv, ReadOptions{Tags: []string{"FileType", "FileName"}})
	if got := get(t, doc, "FileType").String(); got != "CSV" {
		t.Errorf("FileType = %q, want CSV", got)
	}
	if got := get(t, doc, "FileName").String(); got != "data.csv" {
		t.Errorf("FileName = %q", got)
	}
}

func TestReadHostFileTimes(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "photo.jpg")
	mtime := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := os.Chtimes(jpg, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	doc := read(t, jpg, ReadOptions{Tags: []string{"FileModifyDate"}})
	if got := get(t, doc, "FileModifyDate").String(); got != "2001:02:03 04:05:06+00:00" {
		t.Errorf("FileModifyDate = %q", got)
	}
	if !doc.File.ModTime.Equal(mtime) {
		t.Errorf("File.ModTime = %v", doc.File.ModTime)
	}
}

func TestReadSelectionIsConsistent(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "sel.jpg")
	update(t, jpg, Set("XMP:Subject", []string{"a", "b"}), Set("EXIF:Artist", "me"))

	doc := read(t, jpg, ReadOptions{Tags: []string{"FileName", "Directory"}})
	if len(doc.Tags) != 2 || get(t, doc, "FileName").String() != "sel.jpg" || get(t, doc, "Directory").String() != filepath.Dir(jpg) {
		t.Errorf("selected tags = %+v", doc.Tags)
	}

	doc = read(t, jpg, ReadOptions{Exclude: []string{"FileName", "Directory", "XMP:Subject", "EXIF:Artist"}})
	for _, q := range []string{"FileName", "Directory", "Subject", "Artist"} {
		if _, ok := doc.Get(q); ok {
			t.Errorf("excluded tag %s returned", q)
		}
	}

	doc = read(t, jpg, ReadOptions{Tags: []string{"XMP-dc:*"}})
	if len(doc.Tags) != 1 || doc.Tags[0].Name != "Subject" {
		t.Errorf("XMP-dc:* = %+v", doc.Tags)
	}
}

func TestListValuesKeepTheirItems(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "list.jpg")
	update(t, jpg, Set("XMP:Subject", []string{"alpha, beta", "gamma"}))
	tag := get(t, read(t, jpg, ReadOptions{}), "Subject")
	if got := tag.Strings(); !slices.Equal(got, []string{"alpha, beta", "gamma"}) {
		t.Errorf("Subject = %#v", tag.Value)
	}

	update(t, jpg, Add("XMP:Subject", "delta"), Remove("XMP:Subject", "gamma"))
	got := get(t, read(t, jpg, ReadOptions{}), "Subject").Strings()
	if !slices.Equal(got, []string{"alpha, beta", "delta"}) {
		t.Errorf("Subject after add/remove = %q", got)
	}

	// A single-item list is still a list.
	update(t, jpg, Set("XMP:Subject", []string{"only"}))
	if v := get(t, read(t, jpg, ReadOptions{}), "Subject").Value; !slices.Equal(v.([]any), []any{"only"}) {
		t.Errorf("single item Subject = %#v", v)
	}
}

func TestBinaryValues(t *testing.T) {
	jpg := filepath.Join("testdata", "test.jpg")
	doc := read(t, jpg, ReadOptions{Tags: []string{"ThumbnailImage"}})
	bin, ok := get(t, doc, "ThumbnailImage").Value.(Binary)
	if !ok || bin.Size != 1378 || bin.Data != nil {
		t.Fatalf("ThumbnailImage = %#v", get(t, doc, "ThumbnailImage").Value)
	}
	doc = read(t, jpg, ReadOptions{Tags: []string{"ThumbnailImage"}, Binary: true})
	bin = get(t, doc, "ThumbnailImage").Value.(Binary)
	if len(bin.Data) != 1378 || !bytes.HasPrefix(bin.Data, []byte{0xff, 0xd8}) {
		t.Errorf("ThumbnailImage data: %d bytes", len(bin.Data))
	}
}

func TestRawValues(t *testing.T) {
	doc := read(t, filepath.Join("testdata", "test.jpg"), ReadOptions{Tags: []string{"Orientation", "ExposureTime"}, Raw: true})
	if v, ok := get(t, doc, "Orientation").Value.(string); !ok || v != "1" {
		t.Errorf("Orientation = %#v", get(t, doc, "Orientation").Value)
	}
	if v := get(t, doc, "ExposureTime").String(); v != "0.00625" {
		t.Errorf("ExposureTime = %q", v)
	}
}

func TestStructValues(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "struct.jpg")
	update(t, jpg, Set("XMP-iptcCore:CreatorContactInfo", map[string]any{"CiAdrCity": "Kyoto", "CiEmailWork": "a@example.com"}))
	doc := read(t, jpg, ReadOptions{Tags: []string{"XMP:CreatorContactInfo"}, Struct: true})
	m, ok := get(t, doc, "CreatorContactInfo").Value.(map[string]any)
	if !ok || m["CiAdrCity"] != "Kyoto" || m["CiEmailWork"] != "a@example.com" {
		t.Errorf("CreatorContactInfo = %#v", get(t, doc, "CreatorContactInfo").Value)
	}
}

func TestNowUsesTheClock(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "now.jpg")
	before := time.Now().UTC()
	update(t, jpg, Set("XMP:CreateDate", "now"))
	got := get(t, read(t, jpg, ReadOptions{}), "XMP:CreateDate").String()
	ts, err := time.Parse("2006:01:02 15:04:05-07:00", got)
	if err != nil || ts.Before(before.Add(-2*time.Second)) || ts.After(time.Now().Add(2*time.Second)) {
		t.Errorf("CreateDate = %q (%v), want around %v", got, err, before)
	}
}

func TestInjectedClock(t *testing.T) {
	fixed := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	e, err := New(context.Background(), Config{CacheDir: cacheDir, Now: func() time.Time { return fixed }})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	jpg := copyTestdata(t, "test.jpg", "clock.jpg")
	if _, err := e.UpdateFile(context.Background(), jpg, []Edit{Set("XMP:CreateDate", "now")}, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	doc, err := e.ReadFile(context.Background(), jpg, ReadOptions{Tags: []string{"XMP:CreateDate"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := get(t, doc, "CreateDate").String(); got != "2030:01:02 03:04:05+00:00" {
		t.Errorf("CreateDate = %q", got)
	}
}

func TestUnicodeAndQuotesRoundTrip(t *testing.T) {
	pdf := copyTestdata(t, "test.pdf", "u.pdf")
	values := []string{"O'Brien", `say "hi"`, `C:\Users\x`, `x'.die("injected").'`, `$0 @ARGV %ENV`, "日本語のタイトル", "camera 📷"}
	for _, v := range values {
		update(t, pdf, Set("Author", v))
		if got := get(t, read(t, pdf, ReadOptions{Tags: []string{"Author"}}), "Author").String(); got != v {
			t.Errorf("Author = %q, want %q", got, v)
		}
	}
}

// https://github.com/yashikota/exiftool-go/issues/10
func TestPDFWriteProducesValidPDF(t *testing.T) {
	src := copyTestdata(t, "test.pdf", "src.pdf")
	dst := filepath.Join(filepath.Dir(src), "out.pdf")
	res, err := testEngine.WriteFile(context.Background(), src, dst, []Edit{Set("Creator", "Test")}, WriteOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("WriteFile = %+v, %v", res, err)
	}
	data, _ := os.ReadFile(dst)
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		t.Fatalf("output is not a PDF")
	}
	if got := get(t, read(t, dst, ReadOptions{}), "Creator").String(); got != "Test" {
		t.Errorf("Creator = %q", got)
	}
}

func TestWriteResultReportsUnchanged(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "nochange.jpg")
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(jpg, old, old)
	res := update(t, jpg, Set("PDF:Title", "not for JPEG"))
	if res.Changed {
		t.Errorf("Changed = true for a tag that does not apply")
	}
	if info, _ := os.Stat(jpg); !info.ModTime().Equal(old) {
		t.Errorf("unchanged file was rewritten")
	}
	if res := update(t, jpg, Set("XMP:Title", "x")); !res.Changed {
		t.Errorf("Changed = false for a real change")
	}
}

func TestWriteFileDoesNotClobber(t *testing.T) {
	src := copyTestdata(t, "test.jpg", "a.jpg")
	dst := copyTestdata(t, "test.pdf", "b.pdf")
	before, _ := os.ReadFile(dst)

	_, err := testEngine.WriteFile(context.Background(), src, dst, []Edit{Set("Artist", "x")}, WriteOptions{})
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("err = %v, want fs.ErrExist", err)
	}
	if after, _ := os.ReadFile(dst); !bytes.Equal(before, after) {
		t.Error("existing destination was modified")
	}

	if _, err := testEngine.WriteFile(context.Background(), src, src, []Edit{Set("Artist", "x")}, WriteOptions{Overwrite: true}); err == nil {
		t.Error("WriteFile onto the source succeeded")
	}

	if _, err := testEngine.WriteFile(context.Background(), src, dst, []Edit{Set("Artist", "x")}, WriteOptions{Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if got := get(t, read(t, dst, ReadOptions{}), "Artist").String(); got != "x" {
		t.Errorf("Artist = %q", got)
	}
}

// A failed write must leave the original untouched and no staging files.
func TestFailedWriteKeepsOriginal(t *testing.T) {
	dir := t.TempDir()
	txt := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(txt, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := testEngine.UpdateFile(context.Background(), txt, []Edit{Set("EXIF:Artist", "x")}, WriteOptions{})
	if !errors.Is(err, ErrExifTool) {
		t.Fatalf("err = %v, want an ExifTool error", err)
	}
	if data, _ := os.ReadFile(txt); string(data) != "hello" {
		t.Errorf("original changed: %q", data)
	}

	_, err = testEngine.UpdateFile(context.Background(), txt, []Edit{Set("NoSuchTag", "x")}, WriteOptions{})
	if !errors.Is(err, ErrExifTool) {
		t.Errorf("unknown tag: err = %v", err)
	}

	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("directory has leftovers: %v", entries)
	}
}

func TestWritePermissionsAndModTime(t *testing.T) {
	src := copyTestdata(t, "test.jpg", "perm.jpg")
	if runtime.GOOS != "windows" {
		os.Chmod(src, 0o600)
	}
	mtime := time.Date(2005, 6, 7, 8, 9, 10, 0, time.UTC)
	os.Chtimes(src, mtime, mtime)

	dst := filepath.Join(t.TempDir(), "out.jpg")
	if _, err := testEngine.WriteFile(context.Background(), src, dst, []Edit{Set("Artist", "p")}, WriteOptions{PreserveModTime: true}); err != nil {
		t.Fatal(err)
	}
	si, _ := os.Stat(src)
	di, _ := os.Stat(dst)
	if si.Mode() != di.Mode() {
		t.Errorf("mode = %v, want %v", di.Mode(), si.Mode())
	}
	if !di.ModTime().Equal(mtime) {
		t.Errorf("mtime = %v, want %v", di.ModTime(), mtime)
	}
}

// UpdateFile replaces the file with a new one, so other hard links keep
// the old content.
func TestUpdateFileBreaksHardLink(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "orig.jpg")
	link := filepath.Join(filepath.Dir(jpg), "link.jpg")
	if err := os.Link(jpg, link); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	before, _ := os.ReadFile(link)
	update(t, jpg, Set("Artist", "new"))
	if after, _ := os.ReadFile(link); !bytes.Equal(before, after) {
		t.Error("hard link changed with the updated file")
	}
	if got := get(t, read(t, jpg, ReadOptions{}), "Artist").String(); got != "new" {
		t.Errorf("Artist = %q", got)
	}
}

func TestBinaryWrite(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "bin.jpg")
	thumb := get(t, read(t, jpg, ReadOptions{Tags: []string{"ThumbnailImage"}, Binary: true}), "ThumbnailImage").Value.(Binary)
	update(t, jpg, Delete("ThumbnailImage"))
	if _, ok := read(t, jpg, ReadOptions{}).Get("ThumbnailImage"); ok {
		t.Fatal("thumbnail not deleted")
	}
	update(t, jpg, Set("ThumbnailImage", thumb.Data))
	got := get(t, read(t, jpg, ReadOptions{Tags: []string{"ThumbnailImage"}, Binary: true}), "ThumbnailImage").Value.(Binary)
	if !bytes.Equal(got.Data, thumb.Data) {
		t.Errorf("thumbnail differs after round trip")
	}
}

func TestCancellation(t *testing.T) {
	jpg := filepath.Join("testdata", "test.jpg")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := testEngine.ReadFile(ctx, jpg, ReadOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled ctx: err = %v", err)
	}

	// Interrupt a running operation; the engine must recover.
	interrupted := false
	for d := time.Millisecond; d < 2*time.Second && !interrupted; d *= 2 {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		_, err := testEngine.ReadFile(ctx, jpg, ReadOptions{})
		cancel()
		interrupted = errors.Is(err, context.DeadlineExceeded)
	}
	if !interrupted {
		t.Error("no operation was interrupted")
	}
	read(t, jpg, ReadOptions{})
}

func TestConcurrentUse(t *testing.T) {
	jpg := filepath.Join("testdata", "test.jpg")
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 6 {
		wg.Go(func() {
			doc, err := testEngine.ReadFile(context.Background(), jpg, ReadOptions{Tags: []string{"Model"}})
			if err == nil && get(t, doc, "Model").String() != "Canon EOS 40D" {
				err = errors.New("wrong model")
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}

// The context passed to New only bounds startup.
func TestNewContextDoesNotOutliveStartup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	e, err := New(ctx, Config{CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	cancel()
	doc, err := e.ReadFile(context.Background(), filepath.Join("testdata", "test.jpg"), ReadOptions{Tags: []string{"FileType"}})
	if err != nil || get(t, doc, "FileType").String() != "JPEG" {
		t.Errorf("read after startup ctx cancelled: %v", err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := New(ctx, Config{CacheDir: cacheDir}); !errors.Is(err, context.Canceled) {
		t.Errorf("New with cancelled ctx: err = %v", err)
	}
}

func TestDeleteGroup(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "gps.jpg")
	update(t, jpg, Delete("GPS:all"))
	for _, tag := range read(t, jpg, ReadOptions{}).Tags {
		if tag.Group1 == "GPS" {
			t.Errorf("GPS tag left: %s", tag.Key)
		}
	}
}

func TestAPIOptions(t *testing.T) {
	jpg := filepath.Join("testdata", "test.jpg")
	// Names are case-insensitive, as in ExifTool.
	doc := read(t, jpg, ReadOptions{Tags: []string{"FileSize"}, APIOptions: map[string]any{"byteunit": "Binary"}})
	if got := get(t, doc, "FileSize").String(); got != "7.8 KiB" {
		t.Errorf("FileSize with ByteUnit = %q", got)
	}

	for _, name := range []string{"Filter", "filterw", "Verbose", "HtmlDump", "TextOut", "Charset", "ListJoin", "PrintConv", "Duplicates", "Binary", "Exclude", "NoSuchOption"} {
		opts := map[string]any{name: `$ExifToolGo::pwned = 1`}
		if _, err := testEngine.ReadFile(context.Background(), jpg, ReadOptions{APIOptions: opts}); !errors.Is(err, ErrUnsupportedOption) {
			t.Errorf("read with %s: err = %v", name, err)
		}
		dst := filepath.Join(t.TempDir(), "out.jpg")
		if _, err := testEngine.WriteFile(context.Background(), jpg, dst, []Edit{Set("Artist", "x")}, WriteOptions{APIOptions: opts}); !errors.Is(err, ErrUnsupportedOption) {
			t.Errorf("write with %s: err = %v", name, err)
		}
	}
}

// Every allowed option must exist in the bundled ExifTool.
func TestAPIOptionsExist(t *testing.T) {
	err := testEngine.run(context.Background(), func(s *session) error {
		code := `my $et = Image::ExifTool->new; print join(" ", grep { !exists $$et{OPTIONS}{$_} } qw(` + strings.Join(apiOptions, " ") + `));`
		if err := s.eval(context.Background(), code); err != nil {
			return err
		}
		if unknown := s.stdout.String(); unknown != "" {
			t.Errorf("unknown ExifTool options: %s", unknown)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Requests must not leave anything behind in the reused session, even if
// the Go-side validation is bypassed.
func TestBridgeIsolatesRequests(t *testing.T) {
	jpg, _ := filepath.Abs(filepath.Join("testdata", "test.jpg"))
	err := testEngine.run(context.Background(), func(s *session) error {
		ctx := context.Background()
		s.fs.bind("in/test.jpg", jpg, false)
		req := func(opts map[string]any) error {
			var res readResponse
			return s.call(ctx, map[string]any{"op": "read", "path": ioMount + "/in/test.jpg", "tags": []string{"FileType"}, "options": opts}, &res)
		}
		var be *bridgeError
		if err := req(map[string]any{"Filter": `$ExifToolGo::pwned = 1`}); !errors.As(err, &be) || !strings.Contains(err.Error(), "unsupported API option") {
			t.Errorf("Filter reached ExifTool: err = %v", err)
		}
		if err := req(map[string]any{"TimeZone": "JST-9"}); err != nil {
			return err
		}
		if err := s.eval(ctx, `print defined($ExifToolGo::pwned) ? "pwned" : "", "|", $ENV{TZ} // "";`); err != nil {
			return err
		}
		if got := s.stdout.String(); got != "|" {
			t.Errorf("session state leaked: %q", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// DateFormat goes through POSIX::strftime in ExifTool.
// The pure-Perl POSIX stub behind DateFormat formatting.
func TestPosixStub(t *testing.T) {
	err := testEngine.run(context.Background(), func(s *session) error {
		if err := s.eval(context.Background(), `
use POSIX;
print POSIX::strftime("%Y-%m-%d %H:%M:%S|%s|%z|%Z", 5, 4, 3, 2, 1, 101), "\n";
print POSIX::strftime("%Y-%m-%d %s", 0, 0, 0, 1, 0, 60), "\n";
print POSIX::strftime("%Y-%m-%d %s", 0, 0, 0, 1, 0, 140), "\n";
print POSIX::strftime("%Y-%m-%d", 0, 0, 0, 0, 0, 108), "\n";
`); err != nil {
			return err
		}
		lines := strings.Split(strings.TrimSpace(s.stdout.String()), "\n")
		want := []string{
			"2001-02-02 03:04:05|981083045|+0000|UTC",
			"1960-01-01 -315619200",
			"2040-01-01 2208988800",
			"2007-12-31",
		}
		if !slices.Equal(lines, want) {
			t.Errorf("got %q, want %q", lines, want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDateFormatValues(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "dates.jpg")
	update(t, jpg, Set("EXIF:DateTimeOriginal", "1960:01:02 03:04:05"))
	doc := read(t, jpg, ReadOptions{Tags: []string{"DateTimeOriginal"}, APIOptions: map[string]any{"DateFormat": "%s"}})
	if got := get(t, doc, "DateTimeOriginal").String(); got != "-315521755" {
		t.Errorf("%%s = %q, want -315521755", got)
	}
	update(t, jpg, Set("EXIF:DateTimeOriginal", "2040:01:02 03:04:05"))
	doc = read(t, jpg, ReadOptions{Tags: []string{"DateTimeOriginal"}, APIOptions: map[string]any{"DateFormat": "%Y-%m-%d"}})
	if got := get(t, doc, "DateTimeOriginal").String(); got != "2040-01-02" {
		t.Errorf("DateTimeOriginal = %q", got)
	}
}

func TestDateFormatOption(t *testing.T) {
	doc := read(t, filepath.Join("testdata", "test.jpg"), ReadOptions{
		Tags:       []string{"DateTimeOriginal"},
		APIOptions: map[string]any{"DateFormat": "%Y/%m/%d"},
	})
	if got := get(t, doc, "DateTimeOriginal").String(); got != "2008/05/30" {
		t.Errorf("DateTimeOriginal = %q", got)
	}
}

func TestClose(t *testing.T) {
	e, err := New(context.Background(), Config{CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := e.ReadFile(context.Background(), filepath.Join("testdata", "test.jpg"), ReadOptions{}); !errors.Is(err, ErrClosed) {
		t.Errorf("after Close: err = %v", err)
	}
}

func newEngine(t *testing.T, cfg Config) *Engine {
	t.Helper()
	if cfg.CacheDir == "" {
		cfg.CacheDir = cacheDir
	}
	e, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

// blockCommit makes writes on e stop right before they commit, until the
// returned release function is called.
func blockCommit(e *Engine) (reached <-chan struct{}, release func()) {
	r := make(chan struct{})
	gate := make(chan struct{})
	e.testHookBeforeCommit = func() {
		close(r)
		<-gate
	}
	return r, sync.OnceFunc(func() { close(gate) })
}

func TestCloseWaitsForCommit(t *testing.T) {
	e := newEngine(t, Config{})
	reached, release := blockCommit(e)
	defer release()
	src := filepath.Join("testdata", "test.jpg")
	dst := filepath.Join(t.TempDir(), "out.jpg")

	writeDone := make(chan error, 1)
	go func() {
		_, err := e.WriteFile(context.Background(), src, dst, []Edit{Set("Artist", "x")}, WriteOptions{})
		writeDone <- err
	}()
	<-reached

	// Several concurrent Close calls: none may return before the write
	// has been committed.
	closed := make(chan error, 3)
	for range 3 {
		go func() { closed <- e.Close() }()
	}
	// New operations are refused as soon as Close has started.
	for {
		_, err := e.ReadFile(context.Background(), src, ReadOptions{})
		if errors.Is(err, ErrClosed) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-closed:
		t.Fatalf("Close returned before the write finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := os.Stat(dst); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("destination exists before commit: %v", err)
	}

	release()
	if err := <-writeDone; err != nil {
		t.Fatalf("write: %v", err)
	}
	for range 3 {
		if err := <-closed; err != nil {
			t.Errorf("Close: %v", err)
		}
	}
	if _, err := os.Stat(dst); err != nil {
		t.Errorf("destination after Close: %v", err)
	}
}

func TestCancelBeforeCommitChangesNothing(t *testing.T) {
	e := newEngine(t, Config{})
	ctx, cancel := context.WithCancel(context.Background())
	e.testHookBeforeCommit = cancel
	jpg := copyTestdata(t, "test.jpg", "c.jpg")
	before, _ := os.ReadFile(jpg)

	_, err := e.UpdateFile(ctx, jpg, []Edit{Set("Artist", "x")}, WriteOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if after, _ := os.ReadFile(jpg); !bytes.Equal(before, after) {
		t.Error("file changed after cancellation")
	}
	if entries, _ := os.ReadDir(filepath.Dir(jpg)); len(entries) != 1 {
		t.Errorf("leftovers: %v", entries)
	}
}

func TestClosedEngineAlwaysReturnsErrClosed(t *testing.T) {
	e := newEngine(t, Config{})
	e.Close()
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "missing.jpg")
	if _, err := e.ReadFile(ctx, missing, ReadOptions{APIOptions: map[string]any{"Filter": "x"}}); !errors.Is(err, ErrClosed) {
		t.Errorf("ReadFile: %v", err)
	}
	if _, err := e.WriteFile(ctx, missing, missing, nil, WriteOptions{}); !errors.Is(err, ErrClosed) {
		t.Errorf("WriteFile: %v", err)
	}
	if _, err := e.UpdateFile(ctx, missing, []Edit{Set("FileName", "x")}, WriteOptions{}); !errors.Is(err, ErrClosed) {
		t.Errorf("UpdateFile: %v", err)
	}
}

// Concurrent updates of one file through one Engine must not lose changes.
func TestConcurrentUpdatesOfOneFile(t *testing.T) {
	e := newEngine(t, Config{MaxSessions: 4})
	jpg := copyTestdata(t, "test.jpg", "same.jpg")
	const n = 8
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if _, err := e.UpdateFile(context.Background(), jpg, []Edit{Add("XMP:Subject", fmt.Sprint("k", i))}, WriteOptions{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got := get(t, read(t, jpg, ReadOptions{}), "Subject").Strings()
	slices.Sort(got)
	if len(got) != n {
		t.Errorf("Subject = %q, want %d items", got, n)
	}
}

func TestEditSemantics(t *testing.T) {
	const tag = "XMP:Subject"
	for _, tc := range []struct {
		name  string
		edits []Edit
		want  []string // nil: deleted
	}{
		{"set set", []Edit{Set(tag, "a"), Set(tag, "b")}, []string{"b"}},
		{"add set", []Edit{Add(tag, "a"), Set(tag, "b")}, []string{"b"}},
		{"set delete", []Edit{Set(tag, "a"), Delete(tag)}, nil},
		{"delete set", []Edit{Delete(tag), Set(tag, "a")}, []string{"a"}},
		{"add add", []Edit{Add(tag, "a"), Add(tag, "b")}, []string{"x", "y", "a", "b"}},
		// Queued edits interact as ExifTool decides, not sequentially:
		// the values are queued and applied together at write time.
		{"add remove (upstream)", []Edit{Add(tag, "a"), Remove(tag, "a")}, []string{"x", "y", "a"}},
		{"remove existing then add it back", []Edit{Remove(tag, "x"), Add(tag, "x")}, []string{"x", "y"}},
		{"remove missing then add it", []Edit{Remove(tag, "a"), Add(tag, "a")}, []string{"x", "y", "a"}},
		{"remove remove", []Edit{Remove(tag, "x"), Remove(tag, "y")}, nil},
		{"set list", []Edit{Set(tag, []string{"a", "b"})}, []string{"a", "b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jpg := copyTestdata(t, "test.jpg", "e.jpg")
			update(t, jpg, Set(tag, []string{"x", "y"}))
			update(t, jpg, tc.edits...)
			tagv, ok := read(t, jpg, ReadOptions{Tags: []string{tag}}).Get(tag)
			switch {
			case tc.want == nil && ok:
				t.Errorf("Subject = %q, want deleted", tagv.Strings())
			case tc.want != nil && (!ok || !slices.Equal(tagv.Strings(), tc.want)):
				t.Errorf("Subject = %q (present %v), want %q", tagv.Strings(), ok, tc.want)
			}
		})
	}

	// Overlapping tags keep their order: ExifTool sees the edits as given.
	jpg := copyTestdata(t, "test.jpg", "r.jpg")
	update(t, jpg, Set("EXIF:Artist", "A"), Delete("EXIF:all"), Set("EXIF:Artist", "B"))
	if got := get(t, read(t, jpg, ReadOptions{}), "Artist").String(); got != "B" {
		t.Errorf("Artist = %q, want B", got)
	}
	// Scalar tags behave the same way.
	update(t, jpg, Set("EXIF:Artist", "a"), Set("EXIF:Artist", "b"))
	if got := get(t, read(t, jpg, ReadOptions{}), "Artist").String(); got != "b" {
		t.Errorf("Artist = %q", got)
	}
}

func TestFileTagsCannotBeEdited(t *testing.T) {
	jpg := copyTestdata(t, "test.jpg", "f.jpg")
	for _, tag := range []string{"FileName", "File:Directory", "System:FileModifyDate", "filepermissions"} {
		if _, err := testEngine.UpdateFile(context.Background(), jpg, []Edit{Set(tag, "x")}, WriteOptions{}); err == nil {
			t.Errorf("%s: accepted", tag)
		}
	}
	if entries, _ := os.ReadDir(filepath.Dir(jpg)); len(entries) != 1 {
		t.Errorf("directory changed: %v", entries)
	}
}

func TestWriteFileWithoutChangesStillCopies(t *testing.T) {
	src := filepath.Join("testdata", "test.jpg")
	dst := filepath.Join(t.TempDir(), "copy.jpg")
	res, err := testEngine.WriteFile(context.Background(), src, dst, []Edit{Set("PDF:Title", "x")}, WriteOptions{})
	if err != nil || res.Changed {
		t.Fatalf("WriteFile = %+v, %v", res, err)
	}
	a, _ := os.ReadFile(src)
	b, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(a, b) {
		t.Errorf("destination is not a copy of the source (%v)", err)
	}
}

func TestBinaryRoundTripFromRead(t *testing.T) {
	src := filepath.Join("testdata", "test.jpg")
	dst := filepath.Join(t.TempDir(), "out.jpg")
	thumb := get(t, read(t, src, ReadOptions{Tags: []string{"ThumbnailImage"}, Binary: true}), "ThumbnailImage")
	// A value read with its data can be written back as is.
	if _, err := testEngine.WriteFile(context.Background(), src, dst, []Edit{Set("ThumbnailImage", thumb.Value)}, WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	got := get(t, read(t, dst, ReadOptions{Tags: []string{"ThumbnailImage"}, Binary: true}), "ThumbnailImage").Value.(Binary)
	if !bytes.Equal(got.Data, thumb.Value.(Binary).Data) {
		t.Error("thumbnail differs")
	}
	// Without its data, a Binary value cannot be written.
	noData := get(t, read(t, src, ReadOptions{Tags: []string{"ThumbnailImage"}}), "ThumbnailImage")
	if _, err := testEngine.WriteFile(context.Background(), src, dst, []Edit{Set("ThumbnailImage", noData.Value)}, WriteOptions{Overwrite: true}); err == nil {
		t.Error("Binary without data accepted")
	}
}

// A session is reused only if its last request completed normally.
func TestSessionReplacedAfterFailure(t *testing.T) {
	e := newEngine(t, Config{MaxSessions: 1})
	var first *session
	err := e.run(context.Background(), func(s *session) error {
		first = s
		return s.eval(context.Background(), `die "boom\n"`)
	})
	if err == nil {
		t.Fatal("die did not fail")
	}
	e.run(context.Background(), func(s *session) error {
		if s == first {
			t.Error("failed session was reused")
		}
		return nil
	})
	read2, err := e.ReadFile(context.Background(), filepath.Join("testdata", "test.jpg"), ReadOptions{Tags: []string{"FileType"}})
	if err != nil || get(t, read2, "FileType").String() != "JPEG" {
		t.Errorf("read after failure: %v", err)
	}
}

func TestMemoryLimit(t *testing.T) {
	e := newEngine(t, Config{MaxMemory: 64 << 20})
	err := e.run(context.Background(), func(s *session) error {
		return s.eval(context.Background(), `my $x = "a" x (256 * 1024 * 1024); print length $x;`)
	})
	if err == nil {
		t.Fatal("allocation beyond MaxMemory succeeded")
	}
	doc, err := e.ReadFile(context.Background(), filepath.Join("testdata", "test.jpg"), ReadOptions{Tags: []string{"FileType"}})
	if err != nil || get(t, doc, "FileType").String() != "JPEG" {
		t.Errorf("read after running out of memory: %v", err)
	}
}

func BenchmarkReadFile(b *testing.B) {
	jpg := filepath.Join("testdata", "test.jpg")
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := testEngine.ReadFile(ctx, jpg, ReadOptions{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriteFile(b *testing.B) {
	src := filepath.Join("testdata", "test.jpg")
	dst := filepath.Join(b.TempDir(), "out.jpg")
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		if _, err := testEngine.WriteFile(ctx, src, dst, []Edit{Set("Artist", "x")}, WriteOptions{Overwrite: true}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNewEngine(b *testing.B) {
	b.ReportAllocs()
	for range b.N {
		e, err := New(context.Background(), Config{CacheDir: cacheDir})
		if err != nil {
			b.Fatal(err)
		}
		e.Close()
	}
}

func TestMaxResponseBytes(t *testing.T) {
	e := newEngine(t, Config{MaxResponseBytes: 64})
	if _, err := e.ReadFile(context.Background(), filepath.Join("testdata", "test.jpg"), ReadOptions{}); !errors.Is(err, errResponseTooLarge) {
		t.Errorf("err = %v, want errResponseTooLarge", err)
	}
}

func TestEncodeValue(t *testing.T) {
	ts := time.Date(2024, 5, 6, 7, 8, 9, 0, time.FixedZone("", 9*3600))
	for _, tc := range []struct {
		in   any
		want string
	}{
		{"x", `"x"`},
		{42, `42`},
		{true, `true`},
		{[]string{"a", "b"}, `["a","b"]`},
		{[]byte{1, 255}, `{"hex":"01ff","t":"binary"}`},
		{Binary{Size: 2, Data: []byte{1, 255}}, `{"hex":"01ff","t":"binary"}`},
		{ts, `"2024:05:06 07:08:09+09:00"`},
		{map[string]any{"k": []int{1}}, `{"t":"struct","v":{"k":[1]}}`},
		// Field names that look like the wire format's markers stay fields.
		{map[string]any{"t": "binary", "hex": "00"}, `{"t":"struct","v":{"hex":"00","t":"binary"}}`},
	} {
		v, err := encodeValue(tc.in)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(v); string(got) != tc.want {
			t.Errorf("encodeValue(%#v) = %s, want %s", tc.in, got, tc.want)
		}
	}
	if _, err := encodeValue(struct{}{}); err == nil {
		t.Error("struct accepted")
	}
	if _, err := encodeValue(Binary{Size: 10}); err == nil {
		t.Error("Binary without data accepted")
	}
	if _, err := encodeValue((*Binary)(nil)); err == nil {
		t.Error("nil *Binary accepted")
	}
	cyclic := []any{nil}
	cyclic[0] = cyclic
	if _, err := encodeValue(cyclic); err == nil {
		t.Error("cyclic value accepted")
	}
	cyclicMap := map[string]any{}
	cyclicMap["self"] = cyclicMap
	if _, err := encodeValue(cyclicMap); err == nil {
		t.Error("cyclic map accepted")
	}
}

func TestDecodeValue(t *testing.T) {
	var wire any
	json.Unmarshal([]byte(`[{"t":"struct","v":{"t":"binary","hex":"00","n":{"t":"binary","size":2,"hex":"0102"}}},{"t":"binary","size":5}]`), &wire)
	decoded, err := decodeValue(wire)
	if err != nil {
		t.Fatal(err)
	}
	got := decoded.([]any)
	st := got[0].(map[string]any)
	if st["t"] != "binary" || st["hex"] != "00" {
		t.Errorf("struct fields = %#v", st)
	}
	if b, ok := st["n"].(Binary); !ok || b.Size != 2 || !bytes.Equal(b.Data, []byte{1, 2}) {
		t.Errorf("nested binary = %#v", st["n"])
	}
	if b, ok := got[1].(Binary); !ok || b.Size != 5 || b.Data != nil {
		t.Errorf("binary without data = %#v", got[1])
	}

	for _, bad := range []string{
		`{"t":"wat"}`,                          // unknown node type
		`{"x":1}`,                              // no type at all
		`{"t":"binary"}`,                       // missing size
		`{"t":"binary","size":-1}`,             // negative size
		`{"t":"binary","size":3,"hex":"0102"}`, // size/data mismatch
		`{"t":"binary","size":1,"hex":"zz"}`,   // invalid hex
		`{"t":"binary","size":1,"extra":2}`,    // unexpected field
		`{"t":"struct"}`,                       // missing value
		`{"t":"struct","v":[]}`,                // value is not an object
		`42`,                                   // bare number
		`true`,                                 // bare bool
		`null`,                                 // null
	} {
		var v any
		if err := json.Unmarshal([]byte(bad), &v); err != nil {
			t.Fatal(err)
		}
		if _, err := decodeValue(v); err == nil {
			t.Errorf("decodeValue(%s) accepted", bad)
		}
	}
}
