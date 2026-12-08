package attachments

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AVP-Dev/akes/internal/domain"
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
	Kind           string `json:"kind"` // "image", "text", "audio", "video", or "document"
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

// GetMany retrieves attachment metadata for the current user in bounded batches.
func (s *Store) GetMany(ctx context.Context, ids []string) (map[string]Attachment, error) {
	out := make(map[string]Attachment, len(ids))
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	userID := domain.UserIDFromContext(ctx)
	for start := 0; start < len(unique); start += 500 {
		end := min(start+500, len(unique))
		batch := unique[start:end]
		placeholders := strings.TrimRight(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, 0, len(batch)+1)
		args = append(args, userID)
		for _, id := range batch {
			args = append(args, id)
		}
		rows, err := s.db.DB().QueryContext(ctx, `
			SELECT id, COALESCE(conversation_id,''), COALESCE(project_id,''), filename, safe_name, mime_type, kind, size_bytes, sha256, storage_path, created_at
			FROM attachments WHERE user_id = ? AND id IN (`+placeholders+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var att Attachment
			if err := rows.Scan(&att.ID, &att.ConversationID, &att.ProjectID, &att.Filename, &att.SafeName, &att.MimeType, &att.Kind, &att.SizeBytes, &att.SHA256, &att.StoragePath, &att.CreatedAt); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[att.ID] = att
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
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
	if len(data) >= 2 && bytes.Equal(data[:2], []byte("BM")) {
		return "image/bmp", "image", nil
	}
	if len(data) >= 4 && (bytes.Equal(data[:4], []byte{'I', 'I', 42, 0}) || bytes.Equal(data[:4], []byte{'M', 'M', 0, 42})) {
		return "image/tiff", "image", nil
	}

	// Safe raster images (intentionally exclude SVG due to XSS risk)
	switch baseMime {
	case "image/png", "image/jpeg", "image/webp", "image/gif", "image/bmp", "image/tiff":
		return baseMime, "image", nil
	}

	ext := strings.ToLower(filepath.Ext(filename))
	if (ext == ".heic" || ext == ".heif") && hasBMFFBrand(data, "heic", "heix", "hevc", "hevx", "mif1", "msf1") {
		return "image/heic", "image", nil
	}
	if ext == ".avif" && hasBMFFBrand(data, "avif", "avis") {
		return "image/avif", "image", nil
	}

	// Audio & video containers (WebM, MKV, Ogg, WAV, MP3, FLAC, MP4/M4A, MOV)
	if bytes.HasPrefix(data, []byte{0x1a, 0x45, 0xdf, 0xa3}) && (ext == ".webm" || ext == ".mkv") &&
		(bytes.Contains(data[:min(len(data), 4096)], []byte("V_VP8")) || bytes.Contains(data[:min(len(data), 4096)], []byte("V_VP9")) ||
			bytes.Contains(data[:min(len(data), 4096)], []byte("V_AV1")) || ext == ".mkv") {
		if ext == ".mkv" {
			return "video/x-matroska", "video", nil
		}
		return "video/webm", "video", nil
	}
	if len(data) >= 12 && bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("AVI ")) {
		return "video/x-msvideo", "video", nil
	}
	if (ext == ".mp4" || ext == ".m4v" || ext == ".mov" || ext == ".3gp") && len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) {
		switch ext {
		case ".mov":
			return "video/quicktime", "video", nil
		case ".3gp":
			return "video/3gpp", "video", nil
		default:
			return "video/mp4", "video", nil
		}
	}
	if bytes.HasPrefix(data, []byte{0x1a, 0x45, 0xdf, 0xa3}) && ext == ".webm" {
		return "audio/webm", "audio", nil
	}
	if bytes.HasPrefix(data, []byte("OggS")) || baseMime == "application/ogg" {
		return "audio/ogg", "audio", nil
	}
	if bytes.HasPrefix(data, []byte("fLaC")) && ext == ".flac" {
		return "audio/flac", "audio", nil
	}
	if len(data) >= 12 && bytes.HasPrefix(data, []byte("FORM")) && (bytes.Equal(data[8:12], []byte("AIFF")) || bytes.Equal(data[8:12], []byte("AIFC"))) {
		return "audio/aiff", "audio", nil
	}
	if bytes.HasPrefix(data, []byte("#!AMR\n")) || bytes.HasPrefix(data, []byte("#!AMR-WB\n")) {
		return "audio/amr", "audio", nil
	}
	if len(data) >= 2 && data[0] == 0xff && data[1]&0xf6 == 0xf0 {
		return "audio/aac", "audio", nil
	}
	if baseMime == "audio/wave" || baseMime == "audio/x-wav" || (len(data) > 12 && bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE"))) {
		return "audio/wav", "audio", nil
	}
	if baseMime == "audio/mpeg" || bytes.HasPrefix(data, []byte("ID3")) {
		return "audio/mpeg", "audio", nil
	}
	if ext == ".m4a" && len(data) > 8 && bytes.Equal(data[4:8], []byte("ftyp")) {
		return "audio/mp4", "audio", nil
	}

	if baseMime == "application/pdf" && ext == ".pdf" {
		return baseMime, "document", nil
	}
	if ext == ".rtf" && bytes.HasPrefix(data, []byte(`{\rtf`)) {
		return "application/rtf", "document", nil
	}
	if isZipDocumentExt(ext) && baseMime == "application/zip" {
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil || len(z.File) > 4096 {
			return "", "", ErrUnsupportedType
		}
		if ext == ".zip" {
			if len(z.File) == 0 {
				return "", "", ErrUnsupportedType
			}
			return "application/zip", "document", nil
		}
		if ext == ".epub" {
			if zipHasFile(z.File, "META-INF/container.xml") {
				return "application/epub+zip", "document", nil
			}
			return "", "", ErrUnsupportedType
		}
		if ext == ".pages" || ext == ".numbers" || ext == ".key" {
			if !zipHasPrefix(z.File, "Index/") {
				return "", "", ErrUnsupportedType
			}
			return map[string]string{".pages": "application/vnd.apple.pages", ".numbers": "application/vnd.apple.numbers", ".key": "application/vnd.apple.keynote"}[ext], "document", nil
		}
		target, mime := "word/document.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
		switch ext {
		case ".docm":
			mime = "application/vnd.ms-word.document.macroEnabled.12"
		case ".dotx":
			mime = "application/vnd.openxmlformats-officedocument.wordprocessingml.template"
		case ".dotm":
			mime = "application/vnd.ms-word.template.macroEnabled.12"
		case ".xlsx", ".xlsm", ".xltx", ".xltm":
			target, mime = "xl/workbook.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
			if ext == ".xlsm" || ext == ".xltm" {
				mime = "application/vnd.ms-excel.sheet.macroEnabled.12"
			} else if ext == ".xltx" {
				mime = "application/vnd.openxmlformats-officedocument.spreadsheetml.template"
			}
		case ".pptx", ".pptm", ".potx", ".potm":
			target, mime = "ppt/presentation.xml", "application/vnd.openxmlformats-officedocument.presentationml.presentation"
			if ext == ".pptm" || ext == ".potm" {
				mime = "application/vnd.ms-powerpoint.presentation.macroEnabled.12"
			} else if ext == ".potx" {
				mime = "application/vnd.openxmlformats-officedocument.presentationml.template"
			}
		case ".odt":
			target, mime = "content.xml", "application/vnd.oasis.opendocument.text"
		case ".ods":
			target, mime = "content.xml", "application/vnd.oasis.opendocument.spreadsheet"
		case ".odp":
			target, mime = "content.xml", "application/vnd.oasis.opendocument.presentation"
		}
		for _, f := range z.File {
			match := strings.EqualFold(f.Name, target) || (isWordXML(ext) && strings.EqualFold(f.Name, "word/document2.xml"))
			if match && f.UncompressedSize64 <= 16<<20 {
				return mime, "document", nil
			}
		}
		return "", "", ErrUnsupportedType
	}
	if isLegacyOfficeExt(ext) && isOLECompoundFile(data) {
		mime := map[string]string{".doc": "application/msword", ".xls": "application/vnd.ms-excel", ".ppt": "application/vnd.ms-powerpoint"}[ext]
		return mime, "document", nil
	}

	// Plain text / source code / config formats (must be valid UTF-8 without NUL bytes)
	if !bytes.ContainsRune(data, 0) && utf8.Valid(data) {
		switch ext {
		case ".txt", ".md", ".markdown", ".rst", ".adoc", ".tex", ".log", ".csv", ".tsv",
			".eml", ".ics", ".vcf", ".bib", ".properties", ".env", ".makefile",
			".json", ".jsonl", ".ndjson", ".yaml", ".yml", ".toml", ".xml", ".ini", ".conf", ".cfg",
			".go", ".py", ".js", ".mjs", ".cjs", ".ts", ".tsx", ".jsx", ".vue", ".svelte",
			".rs", ".java", ".kt", ".swift", ".cs", ".php", ".rb", ".c", ".cpp", ".cc", ".h", ".hpp",
			".sh", ".zsh", ".bash", ".ps1", ".bat", ".sql", ".css", ".scss", ".less", ".html", ".htm",
			".proto", ".graphql", ".gql", ".tf", ".hcl", ".diff", ".patch":
			return "text/plain; charset=utf-8", "text", nil
		}
		if strings.HasPrefix(baseMime, "text/plain") {
			return "text/plain; charset=utf-8", "text", nil
		}
	}

	return "", "", ErrUnsupportedType
}

func hasBMFFBrand(data []byte, brands ...string) bool {
	if len(data) < 12 || !bytes.Equal(data[4:8], []byte("ftyp")) {
		return false
	}
	for i := 8; i+4 <= min(len(data), 64); i += 4 {
		for _, brand := range brands {
			if bytes.Equal(data[i:i+4], []byte(brand)) {
				return true
			}
		}
	}
	return false
}

func zipHasFile(files []*zip.File, name string) bool {
	for _, f := range files {
		if strings.EqualFold(f.Name, name) {
			return true
		}
	}
	return false
}

func zipHasPrefix(files []*zip.File, prefix string) bool {
	for _, f := range files {
		if strings.HasPrefix(strings.ToLower(f.Name), strings.ToLower(prefix)) {
			return true
		}
	}
	return false
}

func isZipDocumentExt(ext string) bool {
	switch ext {
	case ".docx", ".docm", ".dotx", ".dotm", ".xlsx", ".xlsm", ".xltx", ".xltm",
		".pptx", ".pptm", ".potx", ".potm", ".odt", ".ods", ".odp", ".zip", ".epub", ".pages", ".numbers", ".key":
		return true
	default:
		return false
	}
}

func isLegacyOfficeExt(ext string) bool {
	return ext == ".doc" || ext == ".xls" || ext == ".ppt"
}

func isOLECompoundFile(data []byte) bool {
	return len(data) >= 8 && bytes.Equal(data[:8], []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1})
}
