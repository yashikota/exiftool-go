package exiftool

import (
	"context"
	"path/filepath"
	"strconv"
	"unicode/utf8"
)

// ReadOptions controls what ReadFile extracts.
type ReadOptions struct {
	// Tags selects the tags to extract, using ExifTool's syntax: names,
	// group-qualified names ("XMP-dc:Subject", "EXIF:*") and wildcards.
	// Empty extracts all tags.
	Tags []string
	// Exclude removes tags from the result, using the same syntax as Tags.
	Exclude []string
	// Raw returns machine-readable values instead of human-readable ones,
	// like ExifTool's -n option: 1.0 instead of "1/1000", 1 instead of
	// "Horizontal (normal)".
	Raw bool
	// Binary includes the content of binary tags in Binary.Data.
	Binary bool
	// Struct returns XMP structures as map[string]any instead of flattened
	// tags.
	Struct bool
	// APIOptions sets additional ExifTool API options by name, for example
	// {"Unknown": 1} or {"DateFormat": "%Y-%m-%d"}.
	// See https://exiftool.org/ExifTool.html#Options. Options that run Perl
	// code (Filter, FilterW), produce output of their own (Verbose,
	// HtmlDump, ...) or conflict with the fields above are rejected with
	// ErrUnsupportedOption.
	APIOptions map[string]any
}

type readResponse struct {
	Tags []struct {
		Key    string `json:"key"`
		Name   string `json:"name"`
		Group0 string `json:"group0"`
		Group1 string `json:"group1"`
		Value  any    `json:"value"`
	} `json:"tags"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
}

// ReadFile extracts metadata from the file at path.
//
// If ExifTool reports an error (for example an unknown or corrupt file),
// ReadFile returns both the partial Document and an *Error.
func (e *Engine) ReadFile(ctx context.Context, path string, opts ReadOptions) (*Document, error) {
	end, err := e.begin()
	if err != nil {
		return nil, err
	}
	defer end()

	apiOpts, err := checkAPIOptions(opts.APIOptions)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, hostErr("read "+path, err)
	}
	// Stat and extraction both happen under the path lock, so the file
	// facts and the tags in one Document come from the same generation
	// of the file (for changes made through this Engine).
	unlock, err := e.paths.lock(ctx, abs)
	if err != nil {
		return nil, err
	}
	defer unlock()

	info, err := statRegular(abs)
	if err != nil {
		return nil, hostErr("read", err)
	}
	doc := &Document{
		Path: abs,
		File: FileInfo{
			Name:    info.Name(),
			Size:    info.Size(),
			Mode:    info.Mode(),
			ModTime: info.ModTime(),
		},
	}

	var res readResponse
	var tags []Tag
	err = e.run(ctx, func(s *session) error {
		name := guestName(abs)
		s.fs.bind("in/"+name, abs, false)
		if err := s.call(ctx, map[string]any{
			"op":      "read",
			"path":    ioMount + "/in/" + name,
			"tags":    nonNil(opts.Tags),
			"exclude": nonNil(opts.Exclude),
			"raw":     opts.Raw,
			"binary":  opts.Binary,
			"struct":  opts.Struct,
			"options": apiOpts,
		}, &res); err != nil {
			return err
		}
		// Decode (and validate) while the session is still checked out,
		// so a malformed response discards it instead of reusing it.
		tags = make([]Tag, 0, len(res.Tags))
		for _, t := range res.Tags {
			v, err := decodeValue(t.Value)
			if err != nil {
				return &bridgeError{"invalid tag value: " + err.Error()}
			}
			tags = append(tags, Tag{Key: t.Key, Name: t.Name, Group0: t.Group0, Group1: t.Group1, Value: v})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	doc.Errors = res.Errors
	doc.Warnings = res.Warnings
	doc.Tags = tags
	for i := range doc.Tags {
		tag := &doc.Tags[i]
		t := res.Tags[i]
		// ExifTool sees the file through the sandbox; report host facts.
		if t.Group1 == "System" {
			switch t.Name {
			case "Directory":
				tag.Value = filepath.Dir(abs)
			case "FileName":
				tag.Value = info.Name()
			case "FilePermissions":
				// WASI does not expose permission bits.
				if !opts.Raw {
					tag.Value = info.Mode().String()
				} else {
					// st_mode of a regular file (S_IFREG | permissions)
					tag.Value = strconv.FormatUint(0o100000|uint64(info.Mode().Perm()), 10)
				}
			}
		}
	}
	if len(doc.Errors) > 0 {
		return doc, &Error{Op: "read", Path: abs, Messages: doc.Errors}
	}
	return doc, nil
}

// guestName is the name under which a host file is shown to ExifTool. The
// real base name is kept whenever possible because ExifTool uses the file
// name and extension to identify some formats.
func guestName(hostPath string) string {
	base := filepath.Base(hostPath)
	if utf8.ValidString(base) && base != "." && base != ".." {
		return base
	}
	ext := filepath.Ext(base)
	if !utf8.ValidString(ext) {
		ext = ""
	}
	return "file" + ext
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
