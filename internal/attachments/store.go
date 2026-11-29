package attachments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/llm"
	"github.com/AVP-Dev/akes/internal/storage"
)

var (
	ErrTooLarge             = errors.New("attachment exceeds maximum allowed size")
	ErrStorageQuotaExceeded = errors.New("storage quota exceeded; delete unused attachments or increase max_storage_bytes")
	ErrUnsupportedType      = errors.New("unsupported or unsafe attachment file type")
	ErrNotFound             = errors.New("attachment not found")
	safeNameRe              = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)
)

// Attachment represents a deduplicated uploaded file stored on disk with metadata in SQLite.
type Attachment struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id,omitempty"`
	ProjectID      string `json:"project_id,omitempty"`
	Filename       string `json:"filename"`
	SafeName       string `json:"safe_name"`
	MimeType       string `json:"mime_type"`
	Kind           string `json:"kind"` // "image", "text", "audio"
	SizeBytes      int64  `json:"size_bytes"`
	SHA256         string `json:"sha256"`
	StoragePath    string `json:"storage_path"`
	CreatedAt      string `json:"created_at"`
}

// Store manages safe upload validation, deduplication, and multimodal part building.
type Store struct {
	db              *storage.Store
	dir             string
	maxBytes        int64
	dataDir         string
	reposDir        string
	workspacesDir   string
	artifactsDir    string
	maxStorageBytes int64
}

func NewStore(db *storage.Store, dir string, maxBytes int64) *Store {
	if maxBytes <= 0 {
		maxBytes = 25 * 1024 * 1024
	}
	return &Store{db: db, dir: dir, maxBytes: maxBytes}
}

// SetStorageQuota configures a total data_dir byte quota enforced before storing new attachments.
func (s *Store) SetStorageQuota(dataDir string, maxStorageBytes int64) {
	s.dataDir = dataDir
	s.maxStorageBytes = maxStorageBytes
}

// SetUserStorageRoots configures per-user storage directories counted toward u.MaxStorageBytes.
func (s *Store) SetUserStorageRoots(reposDir, workspacesDir, artifactsDir string) {
	s.reposDir = reposDir
	s.workspacesDir = workspacesDir
	s.artifactsDir = artifactsDir
}

// Save validates magic bytes, enforces maxBytes, deduplicates by SHA-256, and stores the file safely.
func (s *Store) Save(ctx context.Context, convID, projectID, filename string, r io.Reader) (Attachment, error) {
	if err := os.MkdirAll(s.dir, 0o750); err != nil {
		return Attachment{}, err
	}
	limited := io.LimitReader(r, s.maxBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return Attachment{}, err
	}
	if int64(len(data)) > s.maxBytes {
		return Attachment{}, ErrTooLarge
	}
	if len(data) == 0 {
		return Attachment{}, errors.New("empty attachment")
	}

	safeName := sanitizeFilename(filename)
	mime, kind, err := detectSafeType(safeName, data)
	if err != nil {
		return Attachment{}, err
	}

	userID := domain.UserIDFromContext(ctx)
	sum := sha256.Sum256(data)
	hashHex := hex.EncodeToString(sum[:])

	// Deduplicate by (user_id, sha256) so one user never discovers another user's upload.
	var existing Attachment
	err = s.db.DB().QueryRowContext(ctx, `
		SELECT id, COALESCE(conversation_id,''), COALESCE(project_id,''), filename, safe_name, mime_type, kind, size_bytes, sha256, storage_path, created_at
		FROM attachments WHERE user_id = ? AND sha256 = ? LIMIT 1`, userID, hashHex,
	).Scan(&existing.ID, &existing.ConversationID, &existing.ProjectID, &existing.Filename, &existing.SafeName, &existing.MimeType, &existing.Kind, &existing.SizeBytes, &existing.SHA256, &existing.StoragePath, &existing.CreatedAt)
	if err == nil {
		if _, stErr := os.Stat(existing.StoragePath); stErr == nil {
			return existing, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Attachment{}, err
	}

	if s.maxStorageBytes > 0 && s.dataDir != "" {
		if storage.DirSize(s.dataDir)+int64(len(data)) > s.maxStorageBytes {
			return Attachment{}, ErrStorageQuotaExceeded
		}
	}
	if userID != "" {
		var maxUserBytes int64
		if err := s.db.DB().QueryRowContext(ctx, `SELECT max_storage_bytes FROM users WHERE id = ?`, userID).Scan(&maxUserBytes); err == nil && maxUserBytes > 0 {
			usedUserBytes := storage.UserStorageBytes(s.dir, s.reposDir, s.workspacesDir, s.artifactsDir, userID)
			if usedUserBytes+int64(len(data)) > maxUserBytes {
				return Attachment{}, ErrStorageQuotaExceeded
			}
		}
	}

	id := domain.NewID("att")
	ext := filepath.Ext(safeName)
	diskName := hashHex + ext
	targetDir := s.dir
	if userID != "" {
		targetDir = filepath.Join(s.dir, userID)
		if err := os.MkdirAll(targetDir, 0o750); err != nil {
			return Attachment{}, err
		}
	}
	storagePath := filepath.Join(targetDir, diskName)
	if err := os.WriteFile(storagePath, data, 0o600); err != nil {
		return Attachment{}, err
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var convParam, projParam any
	if convID != "" {
		convParam = convID
	}
	if projectID != "" {
		projParam = projectID
	}
	att := Attachment{
		ID:             id,
		ConversationID: convID,
		ProjectID:      projectID,
		Filename:       filepath.Base(filename),
		SafeName:       safeName,
		MimeType:       mime,
		Kind:           kind,
		SizeBytes:      int64(len(data)),
		SHA256:         hashHex,
		StoragePath:    storagePath,
		CreatedAt:      now,
	}
	_, err = s.db.DB().ExecContext(ctx, `
		INSERT INTO attachments(id, user_id, conversation_id, project_id, filename, safe_name, mime_type, kind, size_bytes, sha256, storage_path, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		att.ID, userID, convParam, projParam, att.Filename, att.SafeName, att.MimeType, att.Kind, att.SizeBytes, att.SHA256, att.StoragePath, att.CreatedAt,
	)
	if err != nil {
		return Attachment{}, err
	}
	return att, nil
}

// Get retrieves attachment metadata by ID scoped to the current user.
func (s *Store) Get(ctx context.Context, id string) (Attachment, error) {
	userID := domain.UserIDFromContext(ctx)
	var att Attachment
	err := s.db.DB().QueryRowContext(ctx, `
		SELECT id, COALESCE(conversation_id,''), COALESCE(project_id,''), filename, safe_name, mime_type, kind, size_bytes, sha256, storage_path, created_at
		FROM attachments WHERE id = ? AND user_id = ?`, id, userID,
	).Scan(&att.ID, &att.ConversationID, &att.ProjectID, &att.Filename, &att.SafeName, &att.MimeType, &att.Kind, &att.SizeBytes, &att.SHA256, &att.StoragePath, &att.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Attachment{}, ErrNotFound
	}
	return att, err
}

// ResolveMessageParts builds multimodal ContentPart blocks for LLM requests (images as base64 data URLs, text as untrusted excerpts).
func (s *Store) ResolveMessageParts(ctx context.Context, text string, attachmentIDs []string) ([]llm.ContentPart, bool, error) {
	parts := []llm.ContentPart{}
	var textBuf strings.Builder
	if strings.TrimSpace(text) != "" {
		textBuf.WriteString(text)
	}
	hasImages := false
	var imgParts []llm.ContentPart

	for _, id := range attachmentIDs {
		att, err := s.Get(ctx, id)
		if err != nil {
			return nil, false, err
		}
		data, err := os.ReadFile(att.StoragePath)
		if err != nil {
			return nil, false, err
		}
		switch att.Kind {
		case "image":
			hasImages = true
			dataURL := fmt.Sprintf("data:%s;base64,%s", att.MimeType, base64.StdEncoding.EncodeToString(data))
			imgParts = append(imgParts, llm.ContentPart{
				Type:     "image_url",
				ImageURL: &llm.ImageURL{URL: dataURL, Detail: "auto"},
			})
		case "text":
			excerpt := string(data)
			if len(excerpt) > 16384 {
				excerpt = excerpt[:16384] + "\n...[truncated]"
			}
			fmt.Fprintf(&textBuf, "\n\n[Attached File: %s (%s)]\n```\n%s\n```", att.SafeName, att.MimeType, excerpt)
		}
	}

	if textBuf.Len() > 0 {
		parts = append(parts, llm.ContentPart{Type: "text", Text: textBuf.String()})
	}
	parts = append(parts, imgParts...)
	return parts, hasImages, nil
}

func sanitizeFilename(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	base = strings.ReplaceAll(base, "..", "_")
	base = safeNameRe.ReplaceAllString(base, "_")
	base = strings.Trim(base, "._")
	if base == "" {
		return "upload.bin"
	}
	if len(base) > 120 {
		ext := filepath.Ext(base)
		base = base[:120-len(ext)] + ext
	}
	return base
}

func detectSafeType(filename string, data []byte) (mime string, kind string, err error) {
	// Reject executable headers (ELF, PE/MZ, Mach-O)
	if len(data) >= 4 {
		if bytes.HasPrefix(data, []byte{0x7f, 'E', 'L', 'F'}) ||
			bytes.HasPrefix(data, []byte{'M', 'Z'}) ||
			bytes.HasPrefix(data, []byte{0xcf, 0xfa, 0xed, 0xfe}) ||
			bytes.HasPrefix(data, []byte{0xfe, 0xed, 0xfa, 0xcf}) {
			return "", "", ErrUnsupportedType
		}
	}

	sniff := http.DetectContentType(data)
	baseMime := strings.Split(sniff, ";")[0]

	// Safe raster images (intentionally exclude SVG due to XSS risk)
	switch baseMime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return baseMime, "image", nil
	}

	// Audio containers (WebM, Ogg, WAV, MP3, MP4/M4A)
	ext := strings.ToLower(filepath.Ext(filename))
	if bytes.HasPrefix(data, []byte{0x1a, 0x45, 0xdf, 0xa3}) || ext == ".webm" {
		return "audio/webm", "audio", nil
	}
	if bytes.HasPrefix(data, []byte("OggS")) || baseMime == "application/ogg" {
		return "audio/ogg", "audio", nil
	}
	if baseMime == "audio/wave" || baseMime == "audio/x-wav" || (len(data) > 12 && bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE"))) {
		return "audio/wav", "audio", nil
	}
	if baseMime == "audio/mpeg" || bytes.HasPrefix(data, []byte("ID3")) || ext == ".mp3" {
		return "audio/mpeg", "audio", nil
	}
	if ext == ".m4a" && len(data) > 8 && bytes.Equal(data[4:8], []byte("ftyp")) {
		return "audio/mp4", "audio", nil
	}

	// Plain text / source code / config formats (must be valid UTF-8 without NUL bytes)
	if !bytes.ContainsRune(data, 0) && utf8.Valid(data) {
		switch ext {
		case ".txt", ".md", ".log", ".csv", ".json", ".yaml", ".yml", ".toml", ".xml",
			".go", ".py", ".js", ".ts", ".tsx", ".jsx", ".rs", ".java", ".c", ".cpp", ".h",
			".sh", ".sql", ".css", ".html", ".diff", ".patch":
			return "text/plain; charset=utf-8", "text", nil
		}
		if strings.HasPrefix(baseMime, "text/plain") {
			return "text/plain; charset=utf-8", "text", nil
		}
	}

	return "", "", ErrUnsupportedType
}
