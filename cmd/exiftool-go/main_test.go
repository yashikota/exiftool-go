package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yashikota/exiftool-go/v2/internal/cli"
)

var (
	bin      string
	testdata string
)

// TestMain builds the binary once and shares a compilation cache between
// all invocations, so each run starts in about a second.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "exiftool-go-bin-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	bin = filepath.Join(dir, "exiftool-go")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "go build: %v\n%s", err, out)
		os.Exit(1)
	}
	os.Setenv(cli.CacheDirEnv, filepath.Join(os.TempDir(), "exiftool-go-test-cache"))
	testdata, _ = filepath.Abs(filepath.Join("..", "..", "testdata"))
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type result struct {
	stdout, stderr string
	code           int
}

func run(t *testing.T, dir string, stdin io.Reader, args ...string) result {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := result{stdout: stdout.String(), stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		res.code = exitErr.ExitCode()
	case err != nil:
		t.Fatalf("run %v: %v", args, err)
	}
	return res
}

func mustRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	res := run(t, dir, nil, args...)
	if res.code != 0 {
		t.Fatalf("%v exited %d\nstdout: %s\nstderr: %s", args, res.code, res.stdout, res.stderr)
	}
	return res.stdout
}

func tag(t *testing.T, dir, name, file string) string {
	t.Helper()
	return strings.TrimRight(mustRun(t, dir, "-s3", "-"+name, file), "\r\n")
}

func copyTo(t *testing.T, dir, name, as string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testdata, name))
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, as)
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestExitCodes(t *testing.T) {
	jpg := filepath.Join(testdata, "test.jpg")
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"version", []string{"-ver"}, 0},
		{"read", []string{"-FileType", jpg}, 0},
		{"missing file", []string{"no-such-file.jpg"}, 1},
		{"write unsupported file", []string{"-Artist=x", "main.go"}, 1},
		{"condition fails", []string{"-if", "$FileType eq 'PNG'", jpg}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if res := run(t, "", nil, tc.args...); res.code != tc.want {
				t.Errorf("exit = %d, want %d\nstdout: %s\nstderr: %s", res.code, tc.want, res.stdout, res.stderr)
			}
		})
	}
}

func TestDateFormatting(t *testing.T) {
	jpg := filepath.Join(testdata, "test.jpg")
	if got := tag(t, "", "DateTimeOriginal", jpg); got == "" {
		t.Fatal("no DateTimeOriginal")
	}
	out := mustRun(t, "", "-d", "%Y", "-s3", "-DateTimeOriginal", jpg)
	if strings.TrimSpace(out) != "2008" {
		t.Errorf("-d %%Y = %q", out)
	}
}

func TestNowIsCurrent(t *testing.T) {
	got := tag(t, "", "Now", filepath.Join(testdata, "test.jpg"))
	ts, err := time.Parse("2006:01:02 15:04:05-07:00", got)
	if err != nil || time.Since(ts).Abs() > time.Minute {
		t.Errorf("Now = %q, host time %v", got, time.Now().UTC())
	}
}

func TestArgumentRoundTrip(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"O'Brien", `say "hi"`, `C:\Users\test\photo.jpg`, `\n\t\u0041`, `x'.die("injected").'`, `$0 @ARGV %ENV`, "日本語のタイトル", "camera 📷"} {
		pdf := copyTo(t, dir, "test.pdf", "rt.pdf")
		mustRun(t, "", "-overwrite_original", "-Author="+v, pdf)
		if got := tag(t, "", "Author", pdf); got != v {
			t.Errorf("Author = %q, want %q", got, v)
		}
		if res := run(t, "", nil, "-echo", v); strings.TrimRight(res.stdout, "\r\n") != v {
			t.Errorf("-echo %q = %q", v, res.stdout)
		}
	}
}

func TestJSONOutput(t *testing.T) {
	pdf := copyTo(t, t.TempDir(), "test.pdf", "j.pdf")
	mustRun(t, "", "-overwrite_original", "-Title=タイトル", "-Author=O'Brien", pdf)
	var got []map[string]any
	if err := json.Unmarshal([]byte(mustRun(t, "", "-j", "-Title", "-Author", pdf)), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0]["Title"] != "タイトル" || got[0]["Author"] != "O'Brien" {
		t.Errorf("JSON = %v", got)
	}
}

func TestWriteModes(t *testing.T) {
	dir := t.TempDir()
	pdf := copyTo(t, dir, "test.pdf", "w.pdf")
	mustRun(t, "", "-Author=backup", pdf)
	if _, err := os.Stat(pdf + "_original"); err != nil {
		t.Errorf("backup not created: %v", err)
	}
	mustRun(t, "", "-overwrite_original", "-Author=nobackup", pdf)
	if got := tag(t, "", "Author", pdf); got != "nobackup" {
		t.Errorf("Author = %q", got)
	}

	out := filepath.Join(dir, "new", "sub", "out.pdf")
	mustRun(t, "", "-o", out, "-Creator=Test", pdf)
	data, _ := os.ReadFile(out)
	if !bytes.HasPrefix(data, []byte("%PDF-")) || tag(t, "", "Creator", out) != "Test" {
		t.Errorf("-o output invalid")
	}

	from := copyTo(t, dir, "test.pdf", "from.pdf")
	mustRun(t, "", "-overwrite_original", "-Author=source author", from)
	mustRun(t, "", "-overwrite_original", "-tagsFromFile", from, "-Author", pdf)
	if got := tag(t, "", "Author", pdf); got != "source author" {
		t.Errorf("tagsFromFile Author = %q", got)
	}
}

// Paths must resolve the same way however they reach ExifTool.
func TestPaths(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	images := filepath.Join(root, "it's a dir 日本")
	os.MkdirAll(work, 0o755)
	os.MkdirAll(images, 0o755)
	jpg := copyTo(t, images, "test.jpg", "my photo's.jpg")
	rel := filepath.Join("..", filepath.Base(images), "my photo's.jpg")

	t.Run("absolute", func(t *testing.T) {
		if got := tag(t, work, "FileName", jpg); got != "my photo's.jpg" {
			t.Errorf("FileName = %q", got)
		}
	})
	t.Run("relative to parent", func(t *testing.T) {
		if got := tag(t, work, "FileType", rel); got != "JPEG" {
			t.Errorf("FileType = %q", got)
		}
	})
	t.Run("argfile on stdin", func(t *testing.T) {
		res := run(t, work, strings.NewReader("-s3\n-FileType\n"+jpg+"\n"+rel+"\n"), "-@", "-")
		if res.code != 0 || strings.Count(res.stdout, "JPEG\n") != 2 {
			t.Errorf("exit=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
		}
	})
	t.Run("argfile on disk", func(t *testing.T) {
		args := filepath.Join(work, "args.txt")
		os.WriteFile(args, []byte("-s3\n-FileType\n"+rel+"\n"), 0o644)
		if out := mustRun(t, work, "-@", "args.txt"); strings.TrimSpace(out) != "JPEG" {
			t.Errorf("stdout = %q", out)
		}
	})
	t.Run("new relative output directory", func(t *testing.T) {
		out := filepath.Join("new", "sub", "out.jpg")
		mustRun(t, work, "-o", out, "-Artist=rel", rel)
		if got := tag(t, work, "Artist", out); got != "rel" {
			t.Errorf("Artist = %q", got)
		}
	})
	t.Run("recursive with extension filter", func(t *testing.T) {
		tree := t.TempDir()
		sub := filepath.Join(tree, "a", "b")
		os.MkdirAll(sub, 0o755)
		copyTo(t, tree, "test.jpg", "one.jpg")
		copyTo(t, sub, "test.jpg", "two.jpg")
		copyTo(t, sub, "test.pdf", "three.pdf")
		names := strings.Fields(mustRun(t, "", "-q", "-r", "-ext", "jpg", "-p", "$FileName", tree))
		slices.Sort(names)
		if !slices.Equal(names, []string{"one.jpg", "two.jpg"}) {
			t.Errorf("names = %q", names)
		}
	})
}

func TestStdinFile(t *testing.T) {
	data, _ := os.ReadFile(filepath.Join(testdata, "test.jpg"))
	res := run(t, "", bytes.NewReader(data), "-s3", "-FileType", "-")
	if res.code != 0 || strings.TrimSpace(res.stdout) != "JPEG" {
		t.Errorf("exit=%d stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
}

func TestExecuteAndFormatting(t *testing.T) {
	jpg := filepath.Join(testdata, "test.jpg")
	pdf := filepath.Join(testdata, "test.pdf")
	if got := strings.Fields(mustRun(t, "", "-s3", "-FileType", jpg, "-execute", "-s3", "-FileType", pdf)); !slices.Equal(got, []string{"JPEG", "PDF"}) {
		t.Errorf("-execute = %q", got)
	}
	if out := mustRun(t, "", "-if", "$ImageWidth > 50", "-p", "$FileName is ${ImageWidth}x$ImageHeight", jpg); strings.TrimSpace(out) != "test.jpg is 100x68" {
		t.Errorf("-p = %q", out)
	}
	if out := mustRun(t, "", "-csv", "-FileType", "-ImageWidth", jpg); !strings.Contains(out, "SourceFile,FileType,ImageWidth") || !strings.Contains(out, "JPEG,100") {
		t.Errorf("-csv = %q", out)
	}
	if out := mustRun(t, "", "-G", "-FileType", pdf); !strings.Contains(out, "[File]") {
		t.Errorf("-G = %q", out)
	}
}

// -stay_open must answer each command as it arrives, including paths that
// were not on the initial command line.
func TestStayOpen(t *testing.T) {
	cmd := exec.Command(bin, "-stay_open", "True", "-@", "-")
	cmd.Dir = t.TempDir()
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()

	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	until := func() []string {
		var got []string
		timeout := time.After(2 * time.Minute)
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("stdout closed, got %q", got)
				}
				if line == "{ready}" {
					return got
				}
				got = append(got, line)
			case <-timeout:
				t.Fatalf("no {ready}, got %q", got)
			}
		}
	}

	io.WriteString(stdin, "-s3\n-FileType\n"+filepath.Join(testdata, "test.jpg")+"\n-execute\n")
	if got := until(); !slices.Equal(got, []string{"JPEG"}) {
		t.Errorf("first = %q", got)
	}
	io.WriteString(stdin, "-s3\n-FileType\n"+filepath.Join(testdata, "test.pdf")+"\n-execute\n")
	if got := until(); !slices.Equal(got, []string{"PDF"}) {
		t.Errorf("second = %q", got)
	}
	io.WriteString(stdin, "-stay_open\nFalse\n")
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Errorf("exit: %v", err)
	}
}
