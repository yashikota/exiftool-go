package cli

import (
	"bufio"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestWindowsGuestPath(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Users\me\a.jpg`: "/C/Users/me/a.jpg",
		`d:/x/y`:            "/D/x/y",
		`new\sub\out.jpg`:   "new/sub/out.jpg",
		`plain`:             "plain",
	} {
		if got := windowsGuestPath(in); got != want {
			t.Errorf("windowsGuestPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWindowsGuestArgs(t *testing.T) {
	exists := func(p string) bool { return p == `photos\a.jpg` }
	got := windowsGuestArgs([]string{
		`-Comment=C:\keep\this`,
		`-Artist<=C:\x\artist.txt`,
		`C:\photos\a.jpg`,
		`photos\a.jpg`,
		`not\a\file`,
		"-o", `new\sub\out.jpg`,
		"-tagsFromFile", `D:\src.jpg`,
		"-csv=C:\\x.csv",
		"-p", `$FileName\t`,
		"-echo", `C:\not\a\path`,
		`\`,
	}, exists)
	want := []string{
		`-Comment=C:\keep\this`,
		`-Artist<=/C/x/artist.txt`,
		"/C/photos/a.jpg",
		"photos/a.jpg",
		`not\a\file`,
		"-o", "new/sub/out.jpg",
		"-tagsFromFile", "/D/src.jpg",
		"-csv=/C/x.csv",
		"-p", `$FileName\t`,
		"-echo", `C:\not\a\path`,
		`\`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("windowsGuestArgs =\n%q\nwant\n%q", got, want)
	}
}

func TestArgReaderTranslatesLines(t *testing.T) {
	a := &argReader{r: bufio.NewReader(strings.NewReader("-s3\r\nC:\\a b\\c.jpg\n# C:\\comment\n-execute\n"))}
	got, err := io.ReadAll(a)
	if err != nil {
		t.Fatal(err)
	}
	want := "-s3\r\n/C/a b/c.jpg\n# C:\\comment\n-execute\n"
	if string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestReadsArgsFromStdin(t *testing.T) {
	if !readsArgsFromStdin([]string{"-stay_open", "True", "-@", "-"}) {
		t.Error("-@ - not detected")
	}
	if readsArgsFromStdin([]string{"-FileType", "-"}) {
		t.Error("image on stdin detected as arguments")
	}
}
