package exiftool

import (
	"bytes"
	"encoding/xml"
	"maps"
	"path/filepath"
	"slices"
	"testing"
)

// Adapt ExifTool 13.69 XMP.t cases 12–17 with the original XMP sidecar.
func TestUpstreamXMPLanguageEditsAreIsolated(t *testing.T) {
	const (
		defaultRights = "© Copyright Phil Harvey"
		frenchRights  = "© Droit d'auteur Phil Harvey"
		otherRights   = "© Copyright Another One"
		germanRights  = "© Urheberrecht Phil Harvey"
		frenchTitle   = "Test fr title"
		defaultTitle  = "dTitle"
	)
	originalRights := map[string]string{"x-default": defaultRights, "fr": frenchRights}
	subject := []string{"test1", "&-&amp;-&"}
	src := corpusPath("XMP.xmp")
	before := fixtureBytes(t, src)
	checkXMPLanguages(t, before, originalRights, nil, subject)

	tests := []struct {
		name   string
		edits  []Edit
		rights map[string]string
		title  map[string]string
	}{
		{"12-replace-default", []Edit{Set("XMP-dc:Rights-x-default", otherRights)},
			map[string]string{"x-default": otherRights, "fr": frenchRights}, nil},
		{"13-add-german", []Edit{Set("XMP-dc:Rights-de-DE", germanRights)},
			map[string]string{"x-default": defaultRights, "fr": frenchRights, "de-DE": germanRights}, nil},
		{"14-delete-default", []Edit{Delete("XMP-dc:Rights-x-default")},
			map[string]string{"fr": frenchRights}, nil},
		{"15-delete-french", []Edit{Delete("XMP-dc:Rights-fr")},
			map[string]string{"x-default": defaultRights}, nil},
		{"16-no-synthetic-default", []Edit{Set("XMP-dc:Title-fr", frenchTitle)},
			originalRights, map[string]string{"fr": frenchTitle}},
		{"17-add-explicit-default", []Edit{Set("XMP-dc:Title-fr", frenchTitle), Set("XMP-dc:Title-x-default", defaultTitle)},
			originalRights, map[string]string{"x-default": defaultTitle, "fr": frenchTitle}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "edited.xmp")
			writeFixture(t, src, dst, tc.edits...)
			checkXMPLanguages(t, fixtureBytes(t, dst), tc.rights, tc.title, subject)
			doc := read(t, dst, ReadOptions{})
			checkXMPDocumentLanguages(t, doc, "Rights", tc.rights)
			checkXMPDocumentLanguages(t, doc, "Title", tc.title)
			if got := get(t, doc, "XMP-dc:Subject").Strings(); !slices.Equal(got, subject) {
				t.Errorf("Go Subject = %q, want %q", got, subject)
			}
			if !bytes.Equal(before, fixtureBytes(t, src)) {
				t.Error("the source sidecar changed while writing a copy")
			}
		})
	}
}

func checkXMPDocumentLanguages(t *testing.T, doc *Document, name string, want map[string]string) {
	t.Helper()
	for _, locale := range []string{"x-default", "fr", "de-DE"} {
		query := "XMP-dc:" + name
		if locale != "x-default" {
			query += "-" + locale
		}
		wantValue, wantOK := want[locale]
		got, ok := doc.Get(query)
		if ok != wantOK || (ok && got.String() != wantValue) {
			t.Errorf("Go %s = %q (%t), want %q (%t)", query, got.String(), ok, wantValue, wantOK)
		}
	}
}

type xmpLanguageItem struct {
	Language string `xml:"http://www.w3.org/XML/1998/namespace lang,attr"`
	Value    string `xml:",chardata"`
}

type xmpLanguageAlt struct {
	Alt struct {
		Items []xmpLanguageItem `xml:"http://www.w3.org/1999/02/22-rdf-syntax-ns# li"`
	} `xml:"http://www.w3.org/1999/02/22-rdf-syntax-ns# Alt"`
}

// Check the actual RDF, independently of the Go tag accessor and without
// requiring any particular prefix spelling, whitespace, or property order.
func checkXMPLanguages(t *testing.T, data []byte, wantRights, wantTitle map[string]string, wantSubject []string) {
	t.Helper()
	var packet struct {
		RDF struct {
			Descriptions []struct {
				Rights  xmpLanguageAlt `xml:"http://purl.org/dc/elements/1.1/ rights"`
				Title   xmpLanguageAlt `xml:"http://purl.org/dc/elements/1.1/ title"`
				Subject struct {
					Bag struct {
						Items []string `xml:"http://www.w3.org/1999/02/22-rdf-syntax-ns# li"`
					} `xml:"http://www.w3.org/1999/02/22-rdf-syntax-ns# Bag"`
				} `xml:"http://purl.org/dc/elements/1.1/ subject"`
			} `xml:"http://www.w3.org/1999/02/22-rdf-syntax-ns# Description"`
		} `xml:"http://www.w3.org/1999/02/22-rdf-syntax-ns# RDF"`
	}
	if err := xml.Unmarshal(data, &packet); err != nil {
		t.Fatalf("parse XMP XML: %v", err)
	}
	rights, title := make(map[string]string), make(map[string]string)
	var subject []string
	add := func(dst map[string]string, items []xmpLanguageItem) {
		for _, item := range items {
			if _, exists := dst[item.Language]; exists || item.Language == "" {
				t.Fatalf("duplicate or absent xml:lang %q", item.Language)
			}
			dst[item.Language] = item.Value
		}
	}
	for _, desc := range packet.RDF.Descriptions {
		add(rights, desc.Rights.Alt.Items)
		add(title, desc.Title.Alt.Items)
		subject = append(subject, desc.Subject.Bag.Items...)
	}
	if !maps.Equal(rights, wantRights) || !maps.Equal(title, wantTitle) || !slices.Equal(subject, wantSubject) {
		t.Errorf("XML Rights = %q, Title = %q, Subject = %q; want %q, %q, %q",
			rights, title, subject, wantRights, wantTitle, wantSubject)
	}
}
