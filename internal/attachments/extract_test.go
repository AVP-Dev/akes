package attachments

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestLocalOfficeExtractionAndArchiveLimit(t *testing.T) {
	pack := func(files map[string]string) []byte {
		t.Helper()
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for name, data := range files {
			w, err := z.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	doc := pack(map[string]string{"word/document.xml": `<document><body><p><r><t>Local text</t></r></p></body></document>`})
	sheet := pack(map[string]string{
		"xl/workbook.xml":          `<workbook/>`,
		"xl/sharedStrings.xml":     `<sst><si><t>Header</t></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="s"><v>0</v></c><c><v>42</v></c></row></sheetData></worksheet>`,
	})
	for _, sample := range []struct {
		name     string
		data     []byte
		expected string
	}{
		{"sample.docx", doc, "Local text"},
		{"sample.xlsx", sheet, "Header\t42"},
	} {
		mime, kind, err := detectSafeType(sample.name, sample.data)
		if err != nil || kind != "document" {
			t.Fatalf("upload %s: %q %v", sample.name, kind, err)
		}
		text, err := ExtractText(Attachment{SafeName: sample.name, MimeType: mime, Kind: kind}, sample.data)
		if err != nil || !strings.Contains(text, sample.expected) {
			t.Fatalf("extract %s: %q %v", sample.name, text, err)
		}
	}
	oversized := pack(map[string]string{"word/document.xml": strings.Repeat("x", (16<<20)+1)})
	if _, _, err := detectSafeType("oversized.docx", oversized); !errors.Is(err, ErrUnsupportedType) {
		t.Fatalf("oversized archive entry was accepted: %v", err)
	}
}

func TestExpandedOfficeAndArchiveExtraction(t *testing.T) {
	pack := func(files map[string]string) []byte {
		t.Helper()
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		for name, data := range files {
			w, err := z.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	samples := []struct {
		name, expected string
		data           []byte
	}{
		{"slides.pptx", "Visible slide text", pack(map[string]string{
			"ppt/presentation.xml":  `<presentation/>`,
			"ppt/slides/slide1.xml": `<sld><p><r><t>Visible slide text</t></r></p></sld>`,
		})},
		{"text.odt", "OpenDocument text", pack(map[string]string{
			"mimetype":    "application/vnd.oasis.opendocument.text",
			"content.xml": `<document><p>OpenDocument text</p></document>`,
		})},
	}
	for _, sample := range samples {
		mime, kind, err := detectSafeType(sample.name, sample.data)
		if err != nil || kind != "document" {
			t.Fatalf("detect %s: kind=%q err=%v", sample.name, kind, err)
		}
		got, err := ExtractText(Attachment{SafeName: sample.name, MimeType: mime, Kind: kind}, sample.data)
		if err != nil || !strings.Contains(got, sample.expected) {
			t.Fatalf("extract %s: text=%q err=%v", sample.name, got, err)
		}
	}

	rtf := []byte(`{\rtf1\ansi First line\par Second line}`)
	got, err := ExtractText(Attachment{SafeName: "notes.rtf", Kind: "document"}, rtf)
	if err != nil || !strings.Contains(got, "First line") || !strings.Contains(got, "Second line") {
		t.Fatalf("extract RTF: text=%q err=%v", got, err)
	}

	archive := pack(map[string]string{"README.md": "Archive text"})
	mime, kind, err := detectSafeType("source.zip", archive)
	if err != nil || mime != "application/zip" || kind != "document" {
		t.Fatalf("detect ZIP: mime=%q kind=%q err=%v", mime, kind, err)
	}
	got, err = ExtractText(Attachment{SafeName: "source.zip", Kind: kind}, archive)
	if err != nil || !strings.Contains(got, "Archive text") {
		t.Fatalf("extract ZIP text: text=%q err=%v", got, err)
	}
}

func TestExpandedCommonMediaSignatures(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		mime string
		kind string
	}{
		{"scan.tiff", []byte{'I', 'I', 42, 0, 8, 0, 0, 0}, "image/tiff", "image"},
		{"photo.avif", []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'a', 'v', 'i', 'f', 0, 0, 0, 0}, "image/avif", "image"},
		{"voice.aac", []byte{0xff, 0xf1, 0x50, 0x80}, "audio/aac", "audio"},
		{"voice.aiff", []byte{'F', 'O', 'R', 'M', 0, 0, 0, 4, 'A', 'I', 'F', 'F'}, "audio/aiff", "audio"},
		{"clip.avi", []byte{'R', 'I', 'F', 'F', 0, 0, 0, 0, 'A', 'V', 'I', ' '}, "video/x-msvideo", "video"},
		{"old.doc", []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}, "application/msword", "document"},
	}
	for _, tc := range cases {
		mime, kind, err := detectSafeType(tc.name, tc.data)
		if err != nil || mime != tc.mime || kind != tc.kind {
			t.Errorf("detect %s: got (%q, %q, %v), want (%q, %q)", tc.name, mime, kind, err, tc.mime, tc.kind)
		}
	}
}

func TestWordRunConcatenationAndTruncationFlag(t *testing.T) {
	pack := func(xml string) []byte {
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		w, err := z.Create("word/document.xml")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(xml)); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	shortDoc := pack(`<w:document><w:body>` +
		`<w:p><w:r><w:t>Окт </w:t></w:r><w:r><w:t>2026 — н.в.</w:t></w:r></w:p>` +
		`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>Role</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>Architect</w:t></w:r></w:p></w:tc></w:tr></w:tbl>` +
		`</w:body></w:document>`)
	mime, kind, err := detectSafeType("cv.docx", shortDoc)
	if err != nil || kind != "document" {
		t.Fatalf("detect docx: %q %v", kind, err)
	}
	got, truncated, err := ExtractTextDetailed(Attachment{SafeName: "cv.docx", MimeType: mime, Kind: kind}, shortDoc)
	if err != nil {
		t.Fatalf("extract docx: %v", err)
	}
	if truncated {
		t.Fatalf("expected short docx not to be truncated")
	}
	if !strings.Contains(got, "Окт 2026 — н.в.") {
		t.Fatalf("expected contiguous Word runs without spurious tabs, got %q", got)
	}
	if !strings.Contains(got, "Role") || !strings.Contains(got, "\tArchitect") {
		t.Fatalf("expected table cell separator, got %q", got)
	}

	longDoc := pack(`<w:document><w:body><w:p><w:r><w:t>` + strings.Repeat("Б", ExcerptBytes+200) + `</w:t></w:r></w:p></w:body></w:document>`)
	_, truncated, err = ExtractTextDetailed(Attachment{SafeName: "long.docx", MimeType: mime, Kind: kind}, longDoc)
	if err != nil {
		t.Fatalf("extract long docx: %v", err)
	}
	if !truncated {
		t.Fatalf("expected oversized docx to report truncated=true")
	}
}
