package exiftool

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"
)

// Document is the result of reading a file.
type Document struct {
	// Path is the absolute path of the file that was read.
	Path string
	// File holds facts about the file taken from the host filesystem.
	File FileInfo
	// Tags lists the extracted tags in the order they appear in the file.
	// The same tag name can occur more than once, for example in different
	// groups.
	Tags []Tag
	// Warnings reported by ExifTool. They do not make the read fail.
	Warnings []string
	// Errors reported by ExifTool. When non-empty, ReadFile also returns an
	// *Error; Tags may still contain what could be extracted.
	Errors []string
}

// FileInfo describes the file on the host filesystem.
type FileInfo struct {
	Name    string
	Size    int64
	Mode    fs.FileMode
	ModTime time.Time
}

// Tag is one extracted metadata value.
type Tag struct {
	// Key is ExifTool's unique key within the document, such as
	// "DateTimeOriginal" or "DateTimeOriginal (1)" for a duplicate.
	Key string
	// Name is the tag name, such as "DateTimeOriginal".
	Name string
	// Group0 is the general group, such as "EXIF", "XMP" or "File".
	Group0 string
	// Group1 is the specific group, such as "ExifIFD", "XMP-dc" or "System".
	Group1 string
	// Value is one of:
	//
	//	string            a single value, exactly as ExifTool formats it
	//	[]any             a list, item by item
	//	map[string]any    a structure, when ReadOptions.Struct is set
	//	Binary            binary data
	//
	// Numbers are strings too. Go never converts them, so they have the
	// digits ExifTool produced: with ReadOptions.Raw, for example, an
	// ExposureTime of "0.00625" or a rational stored as text keeps its exact
	// text, but a value ExifTool itself computed as a floating-point number
	// has the usual 15 significant digits.
	Value any
}

// Binary is binary tag data such as an embedded thumbnail.
type Binary struct {
	// Size is the length of the data in bytes.
	Size int64
	// Data is nil unless ReadOptions.Binary was set.
	Data []byte
}

// String formats the value for display. Lists are joined with ", ".
func (t Tag) String() string { return formatValue(t.Value) }

// Bytes returns the binary data of a Binary value, or false if the value
// is not binary or its data was not loaded.
func (t Tag) Bytes() ([]byte, bool) {
	if b, ok := t.Value.(Binary); ok && b.Data != nil {
		return b.Data, true
	}
	return nil, false
}

// Int64 parses the value (or the first list item) as an integer.
func (t Tag) Int64() (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(t.String()), 10, 64)
	return n, err == nil
}

// Float64 parses the value (or the first list item) as a float.
func (t Tag) Float64() (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(t.String()), 64)
	return f, err == nil
}

// Strings returns the value as a list of strings. A single value becomes a
// one-element list.
func (t Tag) Strings() []string {
	if list, ok := t.Value.([]any); ok {
		out := make([]string, len(list))
		for i, v := range list {
			out[i] = formatValue(v)
		}
		return out
	}
	return []string{formatValue(t.Value)}
}

func formatValue(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		parts := make([]string, len(v))
		for i, e := range v {
			parts[i] = formatValue(e)
		}
		return strings.Join(parts, ", ")
	case Binary:
		return fmt.Sprintf("(Binary data %d bytes)", v.Size)
	default:
		return fmt.Sprint(v)
	}
}

// matches reports whether the tag matches "Name", "Group:Name" (either
// family 0 or 1), case-insensitively as in ExifTool.
func (t Tag) matches(query string) bool {
	group, name, hasGroup := strings.Cut(query, ":")
	if !hasGroup {
		name, group = query, ""
	}
	if !strings.EqualFold(t.Name, name) {
		return false
	}
	return group == "" || strings.EqualFold(t.Group0, group) || strings.EqualFold(t.Group1, group)
}

// Get returns the tag ExifTool considers preferred for query, which is a
// tag name optionally prefixed by a group, as in "Artist" or
// "XMP-dc:Subject".
func (d *Document) Get(query string) (Tag, bool) {
	for _, t := range d.Tags {
		// Duplicates carry a " (N)" suffix in their key; the bare key is the
		// one with the highest priority.
		if t.Key == t.Name && t.matches(query) {
			return t, true
		}
	}
	for _, t := range d.Tags {
		if t.matches(query) {
			return t, true
		}
	}
	return Tag{}, false
}

// All returns every tag matching query, in file order.
func (d *Document) All(query string) []Tag {
	var out []Tag
	for _, t := range d.Tags {
		if t.matches(query) {
			out = append(out, t)
		}
	}
	return out
}

// decodeValue converts the bridge's wire format into Tag.Value types,
// rejecting anything that does not match the protocol: the bridge is
// fixed, so a malformed response is a bug, not data.
func decodeValue(v any) (any, error) {
	switch v := v.(type) {
	case string:
		return v, nil
	case []any:
		for i := range v {
			e, err := decodeValue(v[i])
			if err != nil {
				return nil, err
			}
			v[i] = e
		}
		return v, nil
	case map[string]any:
		switch v["t"] {
		case "binary":
			for k := range v {
				if k != "t" && k != "size" && k != "hex" {
					return nil, fmt.Errorf("binary node with unexpected field %q", k)
				}
			}
			size, ok := v["size"].(float64)
			if !ok || size < 0 || size != float64(int64(size)) {
				return nil, fmt.Errorf("binary node with invalid size %v", v["size"])
			}
			out := Binary{Size: int64(size)}
			if h, present := v["hex"]; present {
				s, ok := h.(string)
				if !ok {
					return nil, errors.New("binary node with non-string hex")
				}
				data, err := hex.DecodeString(s)
				if err != nil {
					return nil, fmt.Errorf("binary node: %w", err)
				}
				if int64(len(data)) != out.Size {
					return nil, fmt.Errorf("binary node size %d, but %d bytes of data", out.Size, len(data))
				}
				out.Data = data
			}
			return out, nil
		case "struct":
			for k := range v {
				if k != "t" && k != "v" {
					return nil, fmt.Errorf("struct node with unexpected field %q", k)
				}
			}
			fields, ok := v["v"].(map[string]any)
			if !ok {
				return nil, errors.New("struct node without an object value")
			}
			for k := range fields {
				e, err := decodeValue(fields[k])
				if err != nil {
					return nil, err
				}
				fields[k] = e
			}
			return fields, nil
		default:
			return nil, fmt.Errorf("unknown value node type %v", v["t"])
		}
	default:
		return nil, fmt.Errorf("unexpected value type %T", v)
	}
}
