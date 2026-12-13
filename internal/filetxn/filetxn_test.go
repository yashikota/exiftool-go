package filetxn

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func stage(t *testing.T, dst, content string) *Staging {
	t.Helper()
	s, err := New(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func TestCommitNew(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "out.jpg")
	mtime := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := stage(t, dst, "new").Commit(context.Background(), Attrs{Mode: 0o644, ModTime: mtime}, false); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(dst)
	info, _ := os.Stat(dst)
	if string(data) != "new" || !info.ModTime().Equal(mtime) {
		t.Errorf("content %q mtime %v", data, info.ModTime())
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v", info.Mode())
	}
	if names := entries(t, dir); len(names) != 1 {
		t.Errorf("leftovers: %v", names)
	}
}

func TestCommitNoReplaceKeepsExisting(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "out.jpg")
	os.WriteFile(dst, []byte("old"), 0o644)
	s := stage(t, dst, "new")
	err := s.Commit(context.Background(), Attrs{Mode: 0o644}, false)
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("err = %v, want fs.ErrExist", err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "old" {
		t.Errorf("existing file replaced: %q", data)
	}
	s.Abort()
	if names := entries(t, dir); len(names) != 1 {
		t.Errorf("leftovers: %v", names)
	}
}

// Of many writers racing to create the same file, exactly one wins.
func TestCommitNoReplaceRace(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "out.jpg")
	const n = 16
	var wg sync.WaitGroup
	errs := make([]error, n)
	stages := make([]*Staging, n)
	for i := range n {
		stages[i] = stage(t, dst, string(rune('a'+i)))
	}
	for i := range n {
		wg.Go(func() { errs[i] = stages[i].Commit(context.Background(), Attrs{Mode: 0o644}, false) })
	}
	wg.Wait()
	ok := 0
	for i, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, fs.ErrExist):
			t.Errorf("writer %d: %v", i, err)
		}
		stages[i].Abort()
	}
	if ok != 1 {
		t.Errorf("%d writers succeeded, want 1", ok)
	}
}

func TestCommitReplace(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "out.jpg")
	os.WriteFile(dst, []byte("old"), 0o644)
	if err := stage(t, dst, "new").Commit(context.Background(), Attrs{Mode: 0o644}, true); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "new" {
		t.Errorf("content %q", data)
	}
}

func TestCommitCancelled(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "out.jpg")
	s := stage(t, dst, "new")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Commit(ctx, Attrs{Mode: 0o644}, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("destination created: %v", err)
	}
	s.Abort()
}

func TestCommitLongFileName(t *testing.T) {
	// 250 characters: close to the 255-byte limit of many filesystems.
	dst := filepath.Join(t.TempDir(), strings.Repeat("a", 250)+".jpg")
	if len(filepath.Base(dst)) > 255 {
		t.Skip("file name too long for this filesystem")
	}
	s, err := New(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(filepath.Base(s.Path())) > 64 {
		t.Fatalf("staging name too long: %s", filepath.Base(s.Path()))
	}
	if err := os.WriteFile(s.Path(), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(context.Background(), Attrs{Mode: 0o644}, false); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "new" {
		t.Errorf("content %q", data)
	}
}

func TestCommitWithoutStagingFile(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "out.jpg")
	s, _ := New(dst)
	if err := s.Commit(context.Background(), Attrs{Mode: 0o644}, true); err == nil {
		t.Error("commit without a staging file succeeded")
	}
	if _, err := os.Stat(dst); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("destination created: %v", err)
	}
}
