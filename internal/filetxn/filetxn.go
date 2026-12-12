// Package filetxn replaces files atomically through a staging file in the
// destination's directory.
//
// Guarantees:
//   - Atomicity: readers of the destination see either the old file or the
//     complete new one. On POSIX systems this is rename(2); on Windows it
//     is MoveFileEx, which is atomic on NTFS for files in one directory.
//   - No clobbering: Commit with replace=false never replaces an existing
//     file. Where that cannot be done atomically, it fails instead.
//   - Durability: the new file's data and attributes are synced before it is
//     published. Syncing the directory entry afterwards is best effort, so a
//     power loss right after Commit may still lose the rename.
//
// A replaced file is a new file: its inode, hard links, owner, ACLs and
// extended attributes are those of the staging file.
package filetxn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// ErrNoReplaceUnsupported is returned by Commit with replace=false when the
// filesystem cannot publish a file without risking replacing another one.
var ErrNoReplaceUnsupported = errors.New("filesystem cannot create a file without replacing an existing one atomically")

// Staging is a reserved staging path next to a destination. The staging
// file itself is created by whoever writes it.
type Staging struct {
	path string
	dst  string
}

// New reserves a staging path in dst's directory. The name does not
// depend on dst's name, so a destination with a near-maximum file name
// still works.
func New(dst string) (*Staging, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	name := ".exiftool-go-" + hex.EncodeToString(b[:]) + ".tmp"
	return &Staging{path: filepath.Join(filepath.Dir(dst), name), dst: dst}, nil
}

// Path is where the new content must be written.
func (s *Staging) Path() string { return s.path }

// Abort removes the staging file if it exists. It is safe to call after
// Commit.
func (s *Staging) Abort() {
	os.Remove(s.path)
}

// Attrs are applied to the new file before it is published.
type Attrs struct {
	Mode    fs.FileMode // permission bits
	ModTime time.Time   // zero leaves the modification time as written
}

// Commit syncs the staging file and moves it to the destination. With
// replace=false it fails with fs.ErrExist if the destination exists.
//
// The commit point is the rename itself: ctx is checked immediately
// before it, after the sync. A cancellation that arrives during the sync
// therefore still prevents publishing, but once the rename has happened
// Commit reports success even if ctx is cancelled.
func (s *Staging) Commit(ctx context.Context, attrs Attrs, replace bool) error {
	f, err := os.OpenFile(s.path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open staging file: %w", err)
	}
	// Attributes first, so that the sync covers them too.
	err = f.Chmod(attrs.Mode.Perm())
	if err == nil && !attrs.ModTime.IsZero() {
		err = os.Chtimes(s.path, time.Time{}, attrs.ModTime)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if replace {
		err = os.Rename(s.path, s.dst)
	} else {
		err = renameNoReplace(s.path, s.dst)
	}
	if err != nil {
		return err
	}
	syncDir(filepath.Dir(s.dst))
	return nil
}

// linkNoReplace publishes src at dst with a hard link, which fails if dst
// exists, and then removes src.
func linkNoReplace(src, dst string) error {
	if err := os.Link(src, dst); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return &fs.PathError{Op: "create", Path: dst, Err: fs.ErrExist}
		}
		return fmt.Errorf("%s: %w (%v)", dst, ErrNoReplaceUnsupported, err)
	}
	os.Remove(src)
	return nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}
