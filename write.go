package exiftool

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/yashikota/exiftool-go/v2/internal/filetxn"
)

// EditOp is the kind of change an Edit makes.
type EditOp string

const (
	OpSet    EditOp = "set"    // replace the value of the tag
	OpDelete EditOp = "delete" // delete the tag
	OpAdd    EditOp = "add"    // add items to a list tag
	OpRemove EditOp = "remove" // remove items from a list tag
)

// Edit is one change to a tag in a file.
//
// The edits of a call are applied in a single write, with the result of
// applying them in order:
//
//	Set(a), Set(b)       -> b
//	Add(a), Set(b)       -> b
//	Set(a), Delete       -> (deleted)
//	Add(a), Remove(a)    -> a is absent
//	Remove(a), Add(a)    -> a is present
//
// Add or Remove after a Set or Delete of the same tag is rejected: use a
// single Set with the final value instead. Edits are matched by their Tag
// string, case-insensitively; "Subject" and "XMP:Subject" count as
// different tags.
//
// Tag uses ExifTool's syntax, optionally group-qualified ("XMP-dc:Subject").
// Tags that describe the file on disk rather than its content (FileName,
// Directory, FileModifyDate, FilePermissions, ...) cannot be edited: the
// destination is chosen by the call and WriteOptions.PreserveModTime keeps
// the modification time.
//
// Value may be a string, a number, a bool, a time.Time, []byte or Binary
// for binary data, a slice for list tags or a map[string]any for XMP
// structures.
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
	// PreserveModTime gives the result the source file's modification
	// time, like ExifTool's -P option.
	PreserveModTime bool
	// APIOptions sets additional ExifTool API options by name, with the same
	// restrictions as ReadOptions.APIOptions.
	APIOptions map[string]any
}

// WriteResult describes a successful write.
type WriteResult struct {
	// Changed is false if ExifTool found nothing to change, for example when
	// the new values equal the old ones or no edit applies to this format.
	// WriteFile still creates the destination in that case.
	Changed bool
	// Warnings reported by ExifTool.
	Warnings []string
}

// WriteFile writes a copy of src with the edits applied to dst. src is
// never modified.
//
// dst must not exist unless opts.Overwrite is set, and must not be src;
// use UpdateFile to modify a file in place. The result gets the permission
// bits of the file it replaces, or of src for a new file.
//
// The destination is published atomically: it is either absent (or its
// old version) or the complete new file. See UpdateFile for what replacing
// a file implies.
//
// If ctx is cancelled before the result is published, nothing is changed
// and ctx.Err() is returned. Once publishing has started, the call
// completes and reports success.
func (e *Engine) WriteFile(ctx context.Context, src, dst string, edits []Edit, opts WriteOptions) (WriteResult, error) {
	return e.write(ctx, src, dst, false, edits, opts)
}

// UpdateFile applies the edits to the file at path. If nothing changes,
// the file is not touched.
//
// The file is replaced atomically by a new file at the same path, so a
// failure leaves the original intact. Only the content, the permission
// bits and (with PreserveModTime) the modification time carry over; the
// new file has its own inode, owner, ACLs and extended attributes, and
// other hard links to the old file keep the old content.
//
// Cancellation works as for WriteFile.
func (e *Engine) UpdateFile(ctx context.Context, path string, edits []Edit, opts WriteOptions) (WriteResult, error) {
	return e.write(ctx, path, path, true, edits, opts)
}

type writeResponse struct {
	Status   int      `json:"status"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
}

func (e *Engine) write(ctx context.Context, src, dst string, inPlace bool, edits []Edit, opts WriteOptions) (WriteResult, error) {
	end, err := e.begin()
	if err != nil {
		return WriteResult{}, err
	}
	defer end()

	reqEdits, err := encodeEdits(edits)
	if err != nil {
		return WriteResult{}, err
	}
	apiOpts, err := checkAPIOptions(opts.APIOptions)
	if err != nil {
		return WriteResult{}, err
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

	// Everything from reading the source to publishing the result happens
	// under the destination's lock, so that concurrent updates of one file
	// are applied one after the other.
	unlock, err := e.paths.lock(ctx, absDst)
	if err != nil {
		return WriteResult{}, err
	}
	defer unlock()

	srcInfo, err := statRegular(absSrc)
	if err != nil {
		return WriteResult{}, hostErr("write", err)
	}
	attrs := filetxn.Attrs{Mode: srcInfo.Mode().Perm()}
	if opts.PreserveModTime {
		attrs.ModTime = srcInfo.ModTime()
	}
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
			attrs.Mode = dstInfo.Mode().Perm()
		case !errors.Is(err, fs.ErrNotExist):
			return WriteResult{}, hostErr("write", err)
		}
	}

	// ExifTool writes straight into the staging file; nothing is buffered
	// in memory.
	staging, err := filetxn.New(absDst)
	if err != nil {
		return WriteResult{}, hostErr("write", err)
	}
	defer staging.Abort()

	var res writeResponse
	err = e.run(ctx, func(s *session) error {
		inName, outName := guestName(absSrc), guestName(absDst)
		s.fs.bind("in/"+inName, absSrc, false)
		s.fs.bind("out/"+outName, staging.Path(), true)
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
	out := WriteResult{Changed: res.Status == 1, Warnings: res.Warnings}
	if len(res.Errors) > 0 || res.Status == 0 {
		return out, &Error{Op: "write", Path: absSrc, Messages: res.Errors}
	}
	if inPlace && !out.Changed {
		return out, nil
	}

	if e.testHookBeforeCommit != nil {
		e.testHookBeforeCommit()
	}
	// The last point at which the operation can be abandoned.
	if err := ctx.Err(); err != nil {
		return WriteResult{}, err
	}
	if err := staging.Commit(attrs, inPlace || opts.Overwrite); err != nil {
		return WriteResult{}, hostErr("write", err)
	}
	return out, nil
}

// fileTags describe the file on disk. ExifTool can "write" them, but here
// the call decides where the file goes and WriteOptions its attributes.
var fileTags = map[string]bool{
	"filename": true, "directory": true, "testname": true,
	"filemodifydate": true, "filecreatedate": true, "fileaccessdate": true,
	"fileinodechangedate": true, "filepermissions": true, "fileattributes": true,
	"fileuserid": true, "filegroupid": true, "hardlink": true, "symlink": true,
	"mditemfslabel": true, "mditemfscreationdate": true,
	"mditemusertags": true, "xattrquarantine": true,
}

// encodeEdits validates the edits and reduces them, per tag, to what
// applying them in order amounts to: at most one Set or Delete, or one Add
// and one Remove with disjoint items. ExifTool queues the values of
// repeated edits instead of applying them one after the other.
func encodeEdits(edits []Edit) ([]map[string]any, error) {
	if len(edits) == 0 {
		return nil, errors.New("exiftool: no edits")
	}
	type tagEdits struct {
		tag      string
		replace  map[string]any // final Set or Delete, if any
		add, rem []any
	}
	var order []*tagEdits
	byTag := map[string]*tagEdits{}
	for i, ed := range edits {
		switch ed.Op {
		case OpSet, OpAdd, OpRemove, OpDelete:
		default:
			return nil, fmt.Errorf("exiftool: edit %d: unknown operation %q", i, ed.Op)
		}
		name := ed.Tag
		if i := strings.LastIndexByte(name, ':'); i >= 0 {
			name = name[i+1:]
		}
		if fileTags[strings.ToLower(name)] {
			return nil, fmt.Errorf("exiftool: edit %d: %s describes the file on disk and cannot be edited", i, ed.Tag)
		}
		v, err := encodeValue(ed.Value)
		if err != nil {
			return nil, fmt.Errorf("exiftool: edit %s: %w", ed.Tag, err)
		}

		key := strings.ToLower(ed.Tag)
		te := byTag[key]
		if te == nil {
			te = &tagEdits{tag: ed.Tag}
			byTag[key] = te
			order = append(order, te)
		}
		switch ed.Op {
		case OpSet, OpDelete:
			te.replace = map[string]any{"op": ed.Op, "tag": ed.Tag, "value": v}
			te.add, te.rem = nil, nil
		case OpAdd, OpRemove:
			if te.replace != nil {
				return nil, fmt.Errorf("exiftool: edit %d: %s of %s after %s; use a single Set with the final value", i, ed.Op, ed.Tag, te.replace["op"])
			}
			items, ok := v.([]any)
			if !ok {
				items = []any{v}
			}
			for _, item := range items {
				if ed.Op == OpAdd {
					// A removal stays queued: ExifTool keeps one copy of an
					// item that is both removed and added.
					te.add = append(without(te.add, item), item)
				} else {
					te.add = without(te.add, item)
					te.rem = append(without(te.rem, item), item)
				}
			}
		}
	}

	var out []map[string]any
	for _, te := range order {
		switch {
		case te.replace != nil:
			out = append(out, te.replace)
		default:
			if len(te.add) > 0 {
				out = append(out, map[string]any{"op": OpAdd, "tag": te.tag, "value": te.add})
			}
			if len(te.rem) > 0 {
				out = append(out, map[string]any{"op": OpRemove, "tag": te.tag, "value": te.rem})
			}
		}
	}
	return out, nil
}

// without returns items without those equal to v.
func without(items []any, v any) []any {
	out := items[:0:0]
	for _, item := range items {
		if !reflect.DeepEqual(item, v) {
			out = append(out, item)
		}
	}
	return out
}

// encodeValue converts a Go value to the bridge's JSON representation.
func encodeValue(v any) (any, error) {
	switch v := v.(type) {
	case nil:
		return nil, nil
	case string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return v, nil
	case []byte:
		return map[string]any{"t": "binary", "hex": hex.EncodeToString(v)}, nil
	case Binary:
		if v.Data == nil && v.Size > 0 {
			return nil, errors.New("binary data was not loaded; read it with ReadOptions.Binary")
		}
		return encodeValue(v.Data)
	case *Binary:
		return encodeValue(*v)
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
		fields := make(map[string]any, rv.Len())
		for it := rv.MapRange(); it.Next(); {
			e, err := encodeValue(it.Value().Interface())
			if err != nil {
				return nil, err
			}
			fields[it.Key().String()] = e
		}
		return map[string]any{"t": "struct", "v": fields}, nil
	case reflect.String:
		return rv.String(), nil
	}
	return nil, fmt.Errorf("unsupported value type %T", v)
}
