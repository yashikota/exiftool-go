package exiftool

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
)

// EditOp is the kind of change an Edit makes.
type EditOp string

const (
	OpSet    EditOp = "set"    // replace all values of the tag
	OpDelete EditOp = "delete" // delete the tag
	OpAdd    EditOp = "add"    // add items to a list tag
	OpRemove EditOp = "remove" // remove items from a list tag
)

// Edit is one change to a tag. Edits are applied in order; a later Set of
// the same tag replaces an earlier one.
//
// Tag uses ExifTool's syntax, optionally group-qualified ("XMP-dc:Subject").
// Value may be a string, a number, a bool, a time.Time, []byte for binary
// data, a slice for list tags or a map[string]any for XMP structures.
type Edit struct {
	Op    EditOp
	Tag   string
	Value any
}

// Set replaces the value of tag. A slice sets every item of a list tag.
func Set(tag string, value any) Edit { return Edit{Op: OpSet, Tag: tag, Value: value} }

// Delete removes tag. Setting an empty string is a different operation: it
// writes an empty value where the format allows it.
func Delete(tag string) Edit { return Edit{Op: OpDelete, Tag: tag} }

// Add appends values to a list tag, keeping existing items.
func Add(tag string, values ...any) Edit { return Edit{Op: OpAdd, Tag: tag, Value: values} }

// Remove deletes the given items from a list tag.
func Remove(tag string, values ...any) Edit { return Edit{Op: OpRemove, Tag: tag, Value: values} }

// WriteOptions controls WriteFile and UpdateFile.
type WriteOptions struct {
	// Overwrite allows WriteFile to replace an existing destination file.
	Overwrite bool
	// Raw interprets values as machine-readable, like ExifTool's -n option.
	Raw bool
	// PreserveModTime keeps the source file's modification time on the
	// result, like ExifTool's -P option.
	PreserveModTime bool
	// APIOptions sets additional ExifTool API options by name, with the same
	// restrictions as ReadOptions.APIOptions.
	APIOptions map[string]any
}

// WriteResult describes a successful write.
type WriteResult struct {
	// Changed is false if ExifTool found nothing to change, for example when
	// the new values equal the old ones or no edit applies to this format.
	Changed bool
	// Warnings reported by ExifTool.
	Warnings []string
}

// WriteFile writes a copy of src with the edits applied to dst. src is
// never modified. The destination is replaced atomically where the
// platform allows it: either the complete new file is in place, or dst is
// left as it was.
//
// dst must not exist unless opts.Overwrite is set, and must not be src;
// use UpdateFile to modify a file in place. dst keeps its permissions if it
// already exists, and gets those of src otherwise.
func (e *Engine) WriteFile(ctx context.Context, src, dst string, edits []Edit, opts WriteOptions) (WriteResult, error) {
	return e.write(ctx, src, dst, false, edits, opts)
}

// UpdateFile applies the edits to the file at path in place. The file is
// replaced atomically where the platform allows it, so a failure leaves the
// original intact. If nothing changes, the file is not touched.
func (e *Engine) UpdateFile(ctx context.Context, path string, edits []Edit, opts WriteOptions) (WriteResult, error) {
	return e.write(ctx, path, path, true, edits, opts)
}

func (e *Engine) write(ctx context.Context, src, dst string, inPlace bool, edits []Edit, opts WriteOptions) (WriteResult, error) {
	if len(edits) == 0 {
		return WriteResult{}, errors.New("exiftool: no edits")
	}
	apiOpts, err := checkAPIOptions(opts.APIOptions)
	if err != nil {
		return WriteResult{}, err
	}
	reqEdits := make([]map[string]any, len(edits))
	for i, ed := range edits {
		switch ed.Op {
		case OpSet, OpAdd, OpRemove, OpDelete:
		default:
			return WriteResult{}, fmt.Errorf("exiftool: edit %d: unknown operation %q", i, ed.Op)
		}
		v, err := encodeValue(ed.Value)
		if err != nil {
			return WriteResult{}, fmt.Errorf("exiftool: edit %s: %w", ed.Tag, err)
		}
		reqEdits[i] = map[string]any{"op": ed.Op, "tag": ed.Tag, "value": v}
	}

	absSrc, err := filepath.Abs(src)
	if err != nil {
		return WriteResult{}, hostErr("write", err)
	}
	absDst, err := filepath.Abs(dst)
	if err != nil {
		return WriteResult{}, hostErr("write", err)
	}
	// Replace the file a symlink points to, not the link itself.
	if real, err := filepath.EvalSymlinks(absDst); err == nil {
		absDst = real
	}
	srcInfo, err := statRegular(absSrc)
	if err != nil {
		return WriteResult{}, hostErr("write", err)
	}
	mode := srcInfo.Mode().Perm()
	if !inPlace {
		dstInfo, err := os.Stat(absDst)
		switch {
		case err == nil && os.SameFile(srcInfo, dstInfo):
			return WriteResult{}, hostErr("write", fmt.Errorf("%s: source and destination are the same file; use UpdateFile", absDst))
		case err == nil && !opts.Overwrite:
			return WriteResult{}, hostErr("write", &fs.PathError{Op: "write", Path: absDst, Err: fs.ErrExist})
		case err == nil && !dstInfo.Mode().IsRegular():
			return WriteResult{}, hostErr("write", fmt.Errorf("%s: not a regular file", absDst))
		case err == nil:
			mode = dstInfo.Mode().Perm()
		case !errors.Is(err, fs.ErrNotExist):
			return WriteResult{}, hostErr("write", err)
		}
	}

	// ExifTool writes straight into a staging file next to the destination,
	// which is then renamed over it. Nothing is buffered in memory.
	staging, err := stagingPath(absDst)
	if err != nil {
		return WriteResult{}, hostErr("write", err)
	}
	defer os.Remove(staging)

	var res struct {
		Result   int      `json:"result"`
		Errors   []string `json:"errors"`
		Warnings []string `json:"warnings"`
	}
	err = e.run(ctx, func(s *session) error {
		inName, outName := guestName(absSrc), guestName(absDst)
		s.fs.bind("in/"+inName, absSrc, false)
		s.fs.bind("out/"+outName, staging, true)
		return s.call(ctx, map[string]any{
			"op":      "write",
			"src":     ioMount + "/in/" + inName,
			"dst":     ioMount + "/out/" + outName,
			"edits":   reqEdits,
			"raw":     opts.Raw,
			"options": apiOpts,
		}, &res)
	})
	if err != nil {
		return WriteResult{}, err
	}
	out := WriteResult{Changed: res.Result == 1, Warnings: res.Warnings}
	if len(res.Errors) > 0 || res.Result == 0 {
		return out, &Error{Op: "write", Path: absSrc, Messages: res.Errors}
	}
	if inPlace && !out.Changed {
		return out, nil
	}

	var modTime time.Time
	if opts.PreserveModTime && !editsFileModifyDate(edits) {
		modTime = srcInfo.ModTime()
	}
	if err := commit(staging, absDst, mode, modTime, inPlace || opts.Overwrite); err != nil {
		return out, hostErr("write", err)
	}
	return out, nil
}

func editsFileModifyDate(edits []Edit) bool {
	for _, ed := range edits {
		_, name, ok := strings.Cut(ed.Tag, ":")
		if !ok {
			name = ed.Tag
		}
		if strings.EqualFold(name, "FileModifyDate") {
			return true
		}
	}
	return false
}

func stagingPath(dst string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".exiftool-go-"+hex.EncodeToString(b[:])+".tmp"), nil
}

// commit makes the staging file durable and moves it to dst.
func commit(staging, dst string, mode fs.FileMode, modTime time.Time, replace bool) error {
	f, err := os.OpenFile(staging, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("ExifTool did not produce an output file: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(staging, mode); err != nil {
		return err
	}
	if !modTime.IsZero() {
		if err := os.Chtimes(staging, time.Time{}, modTime); err != nil {
			return err
		}
	}
	if replace {
		err = os.Rename(staging, dst)
	} else {
		// A hard link fails if dst appeared in the meantime, so an existing
		// file is never clobbered.
		if err = os.Link(staging, dst); err == nil {
			os.Remove(staging)
		} else if !errors.Is(err, fs.ErrExist) {
			if _, statErr := os.Lstat(dst); statErr == nil {
				err = &fs.PathError{Op: "write", Path: dst, Err: fs.ErrExist}
			} else {
				err = os.Rename(staging, dst)
			}
		}
	}
	if err != nil {
		return err
	}
	syncDir(filepath.Dir(dst))
	return nil
}

// syncDir persists a rename on filesystems that need it. It is best effort:
// not every platform can open a directory for syncing.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

// encodeValue converts a Go value to the bridge's JSON representation.
func encodeValue(v any) (any, error) {
	switch v := v.(type) {
	case nil:
		return nil, nil
	case string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return v, nil
	case []byte:
		return map[string]any{"$binary": hex.EncodeToString(v)}, nil
	case time.Time:
		return v.Format("2006:01:02 15:04:05.999999999-07:00"), nil
	case fmt.Stringer:
		return v.String(), nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := range out {
			e, err := encodeValue(rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			out[i] = e
		}
		return out, nil
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return nil, fmt.Errorf("unsupported map key type %s", rv.Type().Key())
		}
		out := make(map[string]any, rv.Len())
		for it := rv.MapRange(); it.Next(); {
			e, err := encodeValue(it.Value().Interface())
			if err != nil {
				return nil, err
			}
			out[it.Key().String()] = e
		}
		return out, nil
	case reflect.String:
		return rv.String(), nil
	}
	return nil, fmt.Errorf("unsupported value type %T", v)
}
