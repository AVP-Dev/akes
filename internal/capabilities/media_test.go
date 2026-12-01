package capabilities

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/attachments"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/storage"
	"github.com/AVP-Dev/akes/internal/tools"
	"github.com/AVP-Dev/akes/internal/users"
)

func testTurn(t *testing.T) (context.Context, *Turn, *tools.Registry) {
	t.Helper()
	dir := t.TempDir()
	db, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	u, err := users.NewStore(db).CreateUser(ctx, "media-user", domain.RoleUser, "test-password-hash", false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	ctx = domain.WithUser(ctx, u)
	conv := "media-test"
	if _, err = db.DB().ExecContext(ctx, `INSERT INTO conversations(id,user_id,title,language,created_at,updated_at) VALUES(?,?,'Media','en','now','now')`, conv, u.ID); err != nil {
		t.Fatal(err)
	}
	turn := &Turn{
		Store: db, Attachments: attachments.NewStore(db, filepath.Join(dir, "attachments"), 0), ConversationID: conv,
		Enabled: true, Language: "en", Slots: map[string]Slot{}, Operations: map[string]Run{}, Allowed: map[string]bool{},
	}
	reg := tools.NewRegistry(64<<10, nil, security.NewRedactor(), db)
	if err := Register(reg); err != nil {
		t.Fatal(err)
	}
	return WithTurn(ctx, turn), turn, reg
}

func requireBinaries(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s unavailable", name)
		}
	}
}

func testPDF(pages int, blank map[int]bool) []byte {
	objects := []string{"<< /Type /Catalog /Pages 2 0 R >>", "", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"}
	var ids strings.Builder
	for page := 1; page <= pages; page++ {
		id := len(objects) + 1
		fmt.Fprintf(&ids, "%d 0 R ", id)
		text := fmt.Sprintf("BT /F1 14 Tf 36 100 Td (Content for page %02d) Tj ET", page)
		if blank[page] {
			text = "0 0 100 100 re S"
		}
		objects = append(objects, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", id+1),
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(text), text))
	}
	objects[1] = fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] >>", pages, ids.String())
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n")
	var offsets []int
	for i, obj := range objects {
		offsets = append(offsets, pdf.Len())
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := pdf.Len()
	fmt.Fprintf(&pdf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return pdf.Bytes()
}

func TestPDFCoverageAndPageBeyondPreview(t *testing.T) {
	requireBinaries(t, "pdfinfo", "pdftotext", "pdftoppm")
	ctx, turn, reg := testTurn(t)
	pdf := testPDF(16, map[int]bool{2: true, 3: true, 15: true})
	att, err := turn.Attachments.Save(ctx, turn.ConversationID, "", "long.pdf", bytes.NewReader(pdf))
	if err != nil {
		t.Fatal(err)
	}
	turn.Allow(ctx, []string{att.ID})
	var ocr []string
	turn.Slots[Document] = Slot{Enabled: true, ModelID: "test-ocr"}
	turn.Operations[Document] = func(ctx context.Context, _ attachments.Attachment, d []byte, page string) (string, error) {
		ocr = append(ocr, page)
		b, err := attachments.RenderPDFPage(ctx, d, page)
		if err != nil {
			return "", err
		}
		if _, err := png.DecodeConfig(bytes.NewReader(b)); err != nil {
			return "", err
		}
		return "OCR page " + page, nil
	}
	preview := turn.Current(ctx, []string{att.ID}, "summarize PDF", 16000)
	for _, fragment := range []string{`"total_pages":16`, `"requested_pages":[1,2,3,4]`, `"processed_pages":[1,2,4]`, `"ocr_pages":[2]`, `"complete":false`, "Content for page 04"} {
		if !strings.Contains(preview, fragment) {
			t.Fatalf("missing %s: %s", fragment, preview)
		}
	}
	if got := turn.Current(ctx, []string{att.ID}, "another question", 16000); got != preview || len(ocr) != 1 {
		t.Fatalf("preview cache mismatch: calls=%v evidence=%s", ocr, got)
	}
	callPage := func(page int) tools.Result {
		return reg.Execute(ctx, "parse_document", fmt.Sprintf(`{"attachment_id":%q,"page":%d}`, att.ID, page))
	}
	page16 := callPage(16)
	if !page16.OK || !strings.Contains(page16.Output, "Content for page 16") || len(ocr) != 1 {
		t.Fatalf("local late page: %+v OCR calls=%v", page16, ocr)
	}
	page15 := callPage(15)
	if !page15.OK || !strings.Contains(page15.Output, "OCR page 15") || len(ocr) != 2 {
		t.Fatalf("OCR late page: %+v OCR calls=%v", page15, ocr)
	}
	if got := callPage(17); got.OK || !strings.Contains(got.Error, "1–16") {
		t.Fatalf("out of range page: %+v", got)
	}
	history := turn.History(ctx, []string{att.ID}, 1000)
	if !strings.Contains(history, `"total_pages":16`) || !strings.Contains(history, `"processed_pages":[15]`) {
		t.Fatalf("coverage lost from stored result: %s", history)
	}
	turn.Enabled = false
	delete(turn.Operations, Document)
	if got := callPage(16); !got.OK || !strings.Contains(got.Output, "Content for page 16") || len(ocr) != 2 {
		t.Fatalf("local PDF with pipeline disabled: %+v", got)
	}

	short, err := turn.Attachments.Save(ctx, turn.ConversationID, "", "short.pdf", bytes.NewReader(testPDF(2, nil)))
	if err != nil {
		t.Fatal(err)
	}
	turn.Allow(ctx, []string{short.ID})
	if got := turn.Current(ctx, []string{short.ID}, "", 16000); !strings.Contains(got, `"complete":true`) {
		t.Fatalf("full text coverage was not marked complete: %s", got)
	}
	if got := turn.Current(ctx, []string{short.ID}, "", 8); !strings.Contains(got, `"complete":false`) || !strings.Contains(got, `"text_truncated":true`) {
		t.Fatalf("context truncation was not marked: %s", got)
	}
}

func TestVideoTimestampAndFrameCache(t *testing.T) {
	requireBinaries(t, "ffmpeg", "ffprobe")
	ctx, turn, reg := testTurn(t)
	path := filepath.Join(t.TempDir(), "colors.mp4")
	// Ordinary MP4 with its index at the end, which requires a seekable input.
	if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=red:s=32x32:d=1:r=4",
		"-f", "lavfi", "-i", "color=blue:s=32x32:d=1:r=4", "-filter_complex", "[0:v][1:v]concat=n=2:v=1:a=0",
		"-c:v", "mpeg4", path).CombinedOutput(); err != nil {
		t.Fatalf("generate video: %v %s", err, out)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	att, err := turn.Attachments.Save(ctx, turn.ConversationID, "", "colors.mp4", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	turn.Allow(ctx, []string{att.ID})
	if got := turn.Current(ctx, []string{att.ID}, "", 16000); !strings.Contains(got, `"scope":"metadata_only"`) || !strings.Contains(got, "2.000000") {
		t.Fatalf("video metadata: %s", got)
	}
	var calls int
	turn.Slots[Vision] = Slot{Enabled: true, ConnectionID: "vision", Revision: "1", ModelID: "m1", MaxOutput: 128}
	turn.Operations[Vision] = func(_ context.Context, att attachments.Attachment, data []byte, q string) (string, error) {
		calls++
		if att.MimeType != "image/png" || !strings.Contains(q, "one frame") || !strings.Contains(q, "Do not infer the audio") {
			t.Fatalf("video scope not forwarded: %q %q", att.MimeType, q)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return "", err
		}
		r, _, b, _ := img.At(10, 10).RGBA()
		if r > b {
			return "red", nil
		}
		return "blue", nil
	}
	call := func(sec float64, question string) (result, tools.Result) {
		b, _ := json.Marshal(map[string]any{"attachment_id": att.ID, "timestamp_seconds": sec, "question": question})
		res := reg.Execute(ctx, "analyze_video", string(b))
		var decoded result
		_ = json.Unmarshal([]byte(res.Output), &decoded)
		return decoded, res
	}
	for _, tc := range []struct {
		sec     float64
		q, want string
		calls   int
	}{
		{0, "color", "red", 1}, {1.25, "color", "blue", 2}, {1.25, "color", "blue", 2}, {1.25, "main color", "blue", 3},
	} {
		got, r := call(tc.sec, tc.q)
		if !r.OK || got.Text != tc.want || got.Scope != "single_video_frame" || got.RequestedTime == nil || *got.RequestedTime != tc.sec || calls != tc.calls {
			t.Fatalf("frame %.2f: %+v %+v calls=%d", tc.sec, got, r, calls)
		}
	}
	for i, mutate := range []func(*Slot){
		func(s *Slot) { s.ModelID = "m2" }, func(s *Slot) { s.Revision = "2" }, func(s *Slot) { s.MaxOutput = 256 },
	} {
		slot := turn.Slots[Vision]
		mutate(&slot)
		turn.Slots[Vision] = slot
		if got, res := call(1.25, "main color"); !res.OK || got.Text != "blue" || calls != 4+i {
			t.Fatalf("model/version/parameter change %d did not invalidate cache: %+v %+v calls=%d", i, got, res, calls)
		}
	}
	if got, res := call(10, "out of duration"); !res.OK || got.Text != "" || got.Status == "" || calls != 6 {
		t.Fatalf("past end of clip: %+v %+v calls=%d", got, res, calls)
	}
}

func TestLocalTextEvidenceTruncationAndWorkspaceHint(t *testing.T) {
	ctx, turn, _ := testTurn(t)
	fullBody := strings.Repeat("Line of CV text with details.\n", 260) // ~7.8 KB (>6000 bytes, <16 KB)
	att, err := turn.Attachments.Save(ctx, turn.ConversationID, "", "cv.txt", strings.NewReader(fullBody))
	if err != nil {
		t.Fatal(err)
	}
	turn.Allow(ctx, []string{att.ID})

	cur := turn.Current(ctx, []string{att.ID}, "review", 16000)
	if !strings.Contains(cur, `"workspace_path":"inputs/cv.txt"`) {
		t.Fatalf("expected workspace_path hint, got %s", cur)
	}
	if strings.Contains(cur, `"truncated":true`) {
		t.Fatalf("expected ~7.8 KB document not to be truncated inside 16 KB budget, got %s", cur)
	}

	histFull := turn.History(ctx, []string{att.ID}, 8192)
	if strings.Contains(histFull, `"truncated":true`) {
		t.Fatalf("expected ~7.8 KB history document not to truncate when budget is 8192, got %s", histFull)
	}

	histClipped := turn.History(ctx, []string{att.ID}, 1000)
	if !strings.Contains(histClipped, `"truncated":true`) {
		t.Fatalf("expected clipped history document to set truncated=true, got %s", histClipped)
	}
}
