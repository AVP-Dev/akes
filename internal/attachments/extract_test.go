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
