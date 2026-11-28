package attachments

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/storage"
)

func TestAttachmentValidationDeduplicationAndVisionParts(t *testing.T) {
	dir := t.TempDir()
	db, err := storage.Open(filepath.Join(dir, "akes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	st := NewStore(db, filepath.Join(dir, "att"), 1024)
	ctx := context.Background()

	// Reject ELF binary
	if _, err := st.Save(ctx, "", "", "evil.bin", bytes.NewReader([]byte{0x7f, 'E', 'L', 'F', 0, 0})); !errors.Is(err, ErrUnsupportedType) {
		t.Fatalf("expected ELF binary rejection, got %v", err)
	}

	// Reject oversized file
	if _, err := st.Save(ctx, "", "", "big.txt", bytes.NewReader(bytes.Repeat([]byte("A"), 2048))); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}

	// Valid PNG + deduplication
	pngHeader := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R'}
	a1, err := st.Save(ctx, "", "", "../../screen.png", bytes.NewReader(pngHeader))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(a1.SafeName, "..") || a1.Kind != "image" {
		t.Fatalf("unexpected image metadata: %+v", a1)
	}
	a2, err := st.Save(ctx, "", "", "copy.png", bytes.NewReader(pngHeader))
	if err != nil || a2.ID != a1.ID {
		t.Fatalf("expected SHA-256 deduplication to reuse ID %s, got %+v err=%v", a1.ID, a2, err)
	}

	parts, hasImages, err := st.ResolveMessageParts(ctx, "look at this", []string{a1.ID})
	if err != nil || !hasImages || len(parts) != 2 {
		t.Fatalf("expected 2 multimodal parts with hasImages=true, got %+v hasImages=%v err=%v", parts, hasImages, err)
	}

	// Enforce total storage quota for new non-deduplicated uploads
	st.SetStorageQuota(dir, 10)
	if _, err := st.Save(ctx, "", "", "quota.txt", bytes.NewReader([]byte("exceeds-quota-12345"))); !errors.Is(err, ErrStorageQuotaExceeded) {
		t.Fatalf("expected ErrStorageQuotaExceeded, got %v", err)
	}
}
