package exiftool

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The full-tag query uses ImageInfo's result directly. A harmless excluded
// name forces the separate GetInfo path without removing any real tag.
func TestReadAllMatchesSeparateTagSelection(t *testing.T) {
	broken := filepath.Join(t.TempDir(), "empty.txt")
	if err := os.WriteFile(broken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		opts ReadOptions
	}{
		{corpusPath("ExifTool.jpg"), ReadOptions{Raw: true}},
		{corpusPath("ExtendedXMP.jpg"), ReadOptions{Struct: true}},
		{corpusPath("Nikon.nef"), ReadOptions{Binary: true}},
		{corpusPath("PDF.pdf"), ReadOptions{}},
		{broken, ReadOptions{}},
	} {
		t.Run(filepath.Base(tc.path), func(t *testing.T) {
			ctx := context.Background()
			got, gotErr := testEngine.ReadFile(ctx, tc.path, tc.opts)
			fallback := tc.opts
			fallback.Exclude = []string{"ExifToolGoIntentionalMissingTagForTest"}
			want, wantErr := testEngine.ReadFile(ctx, tc.path, fallback)
			// A read may itself update the host access time. Keep every
			// other file fact, tag value, order, warning and error intact.
			for _, doc := range []*Document{got, want} {
				if doc == nil {
					continue
				}
				for i, tag := range doc.Tags {
					if tag.Group1 == "System" && tag.Name == "FileAccessDate" {
						doc.Tags[i].Value = "<access time>"
					}
				}
			}
			if fmt.Sprint(gotErr) != fmt.Sprint(wantErr) || !reflect.DeepEqual(got, want) {
				t.Fatalf("full-tag and separate tag selection differ: errors %v / %v", gotErr, wantErr)
			}
			if tc.path == broken && (gotErr == nil || got == nil || len(got.Errors) == 0) {
				t.Fatal("the malformed file's diagnostic was hidden")
			}
		})
	}
}
