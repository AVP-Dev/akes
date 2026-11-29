package capabilities

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/AVP-Dev/akes/internal/attachments"
)

const pdfPreviewPages = 4

type pdfCoverage struct {
	TotalPages     int   `json:"total_pages"`
	RequestedPages []int `json:"requested_pages"`
	ProcessedPages []int `json:"processed_pages"`
	OCRPages       []int `json:"ocr_pages,omitempty"`
	Complete       bool  `json:"complete"`
	TextTruncated  bool  `json:"text_truncated"`
}

func (t *Turn) processPDF(ctx context.Context, att attachments.Attachment, r result, query string) (result, error) {
	const op = "pdf"
	r.Operation = op
	localKey := cacheKey(att, op, Slot{}, query)
	if t.cached(ctx, &r, localKey) {
		return r, nil
	}
	run := t.Operations[Document]
	key := localKey
	if run != nil {
		key = cacheKey(att, op, t.Slots[Document], query)
		if t.cached(ctx, &r, key) {
			return r, nil
		}
	}
	data, err := t.Attachments.ReadOriginal(att)
	if err != nil {
		return r, err
	}
	if t.Progress != nil {
		t.Progress(Document)
	}
	coverage := &pdfCoverage{RequestedPages: []int{}, ProcessedPages: []int{}}
	r.PDF = coverage
	coverage.TotalPages, err = attachments.PDFPageCount(ctx, data)
	if err != nil {
		r.Status = "PDF page count unavailable (pdfinfo could not read this document)"
		return r, nil
	}
	first, last := 1, min(coverage.TotalPages, pdfPreviewPages)
	if query != "" {
		page, err := strconv.Atoi(query)
		if err != nil || page < 1 || page > coverage.TotalPages {
			return r, fmt.Errorf("page is outside this PDF (1–%d)", coverage.TotalPages)
		}
		first, last = page, page
	}
	var text strings.Builder
	ocrUsed := false
	localMissing := false
	for page := first; page <= last; page++ {
		coverage.RequestedPages = append(coverage.RequestedPages, page)
		content, truncated, localErr := attachments.PDFPageText(ctx, data, page)
		if localErr != nil {
			localMissing = true
			// The preview may send only one page to OCR. Explicit calls can select
			// any page; remaining pages stay available through the same tool.
			if run == nil || ocrUsed {
				continue
			}
			ocrUsed = true
			content, err = run(ctx, att, data, strconv.Itoa(page))
			if err != nil || strings.TrimSpace(content) == "" {
				continue
			}
			coverage.OCRPages = append(coverage.OCRPages, page)
		}
		coverage.ProcessedPages = append(coverage.ProcessedPages, page)
		chunk := fmt.Sprintf("Page %d:\n%s\n\n", page, content)
		excerpt := attachments.Excerpt(chunk, attachments.ExcerptBytes-text.Len())
		coverage.TextTruncated = coverage.TextTruncated || truncated || len(excerpt) != len(chunk)
		text.WriteString(excerpt)
	}
	coverage.Complete = len(coverage.ProcessedPages) == coverage.TotalPages && !coverage.TextTruncated && len(coverage.OCRPages) == 0
	if len(coverage.ProcessedPages) == 0 {
		r.Status = "No text extracted from the requested pages"
		return r, nil
	}
	if !localMissing {
		return t.save(ctx, r, localKey, text.String())
	}
	if len(coverage.OCRPages) == 0 {
		// A transient or disabled OCR endpoint must not cache this partial result
		// as a successful extraction for later calls.
		r.Text = text.String()
		return r, nil
	}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	return t.save(ctx, r, key, text.String())
}
