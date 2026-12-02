package attachments

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const ExcerptBytes = 16 * 1024

var ErrNoLocalText = errors.New("no local text could be extracted")

func Excerpt(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// ReadOriginal revalidates the content and bounds reads of files stored before G8.
func (s *Store) ReadOriginal(att Attachment) ([]byte, error) {
	file, err := os.Open(att.StoragePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, s.maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > s.maxBytes {
		return nil, ErrTooLarge
	}
	if _, kind, err := detectSafeType(att.SafeName, b); err != nil || kind != att.Kind {
		return nil, ErrUnsupportedType
	}
	return b, nil
}

func ExtractText(att Attachment, data []byte) (string, error) {
	text, _, err := ExtractTextDetailed(att, data)
	return text, err
}

// ExtractTextDetailed extracts bounded local text and reports whether the output
// was truncated at ExcerptBytes.
func ExtractTextDetailed(att Attachment, data []byte) (string, bool, error) {
	switch att.Kind {
	case "text":
		return extractTextFile(att.SafeName, data), len(data) > ExcerptBytes, nil
	case "document":
		switch strings.ToLower(filepath.Ext(att.SafeName)) {
		case ".docx", ".docm", ".dotx", ".dotm", ".xlsx", ".xlsm", ".xltx", ".xltm",
			".pptx", ".pptm", ".potx", ".potm", ".odt", ".ods", ".odp":
			return extractOfficeDetailed(data, filepath.Ext(strings.ToLower(att.SafeName)))
		case ".rtf":
			text, trunc := extractRTFDetailed(data)
			return text, trunc, nil
		case ".zip", ".epub", ".pages", ".numbers", ".key":
			return extractArchiveTextDetailed(data)
		}
	}
	return "", false, ErrNoLocalText
}

func PDFPageCount(ctx context.Context, data []byte) (int, error) {
	b, err := runExtractor(ctx, bytes.NewReader(data), ExcerptBytes, "pdfinfo", "-")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if raw, ok := strings.CutPrefix(line, "Pages:"); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
				return n, nil
			}
		}
	}
	return 0, errors.New("PDF page count unavailable")
}

func PDFPageText(ctx context.Context, data []byte, page int) (text string, truncated bool, err error) {
	n := strconv.Itoa(page)
	b, err := runExtractor(ctx, bytes.NewReader(data), ExcerptBytes+1, "pdftotext", "-q", "-f", n, "-l", n, "-enc", "UTF-8", "-", "-")
	if err != nil && !errors.Is(err, ErrTooLarge) {
		return "", false, err
	}
	text = strings.TrimSpace(strings.ToValidUTF8(string(b), "�"))
	if text == "" {
		return "", false, ErrNoLocalText
	}
	return Excerpt(text, ExcerptBytes), errors.Is(err, ErrTooLarge) || len(text) > ExcerptBytes, nil
}

// RenderPDFPage renders a bounded page image from stdin for adapters accepting raster pages.
func RenderPDFPage(ctx context.Context, data []byte, page string) ([]byte, error) {
	return runExtractor(ctx, bytes.NewReader(data), 6<<20, "pdftoppm", "-q", "-f", page, "-l", page, "-singlefile", "-scale-to", "1600", "-png", "-")
}

func runExtractor(ctx context.Context, input io.Reader, limit int, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH")}
	cmd.Stdin = input
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	b, readErr := io.ReadAll(io.LimitReader(pipe, int64(limit)+1))
	if len(b) > limit {
		cancel()
		_ = cmd.Wait()
		return b[:limit], ErrTooLarge
	}
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return b, readErr
}

func extractOfficeDetailed(data []byte, ext string) (string, bool, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > 4096 {
		return "", false, ErrUnsupportedType
	}
	var out strings.Builder
	var shared []string
	wordDoc := isWordXML(ext)
	for _, f := range z.File {
		if (ext == ".xlsx" || ext == ".xlsm" || ext == ".xltx" || ext == ".xltm") && strings.EqualFold(f.Name, "xl/sharedStrings.xml") {
			err := officeXML(f, func(n string, text string) {
				if n == "si" {
					shared = append(shared, text)
				}
			})
			if err != nil {
				return "", false, err
			}
		}
	}
	sheets := 0
	truncated := false
	for _, f := range z.File {
		word := wordDoc && (strings.EqualFold(f.Name, "word/document.xml") || strings.EqualFold(f.Name, "word/document2.xml"))
		presentation := isPresentationXML(ext) && strings.HasPrefix(strings.ToLower(f.Name), "ppt/slides/slide") && strings.HasSuffix(strings.ToLower(f.Name), ".xml")
		odf := (ext == ".odt" || ext == ".ods" || ext == ".odp") && strings.EqualFold(f.Name, "content.xml")
		sheet := isSpreadsheetXML(ext) && strings.HasPrefix(strings.ToLower(f.Name), "xl/worksheets/sheet") && strings.HasSuffix(strings.ToLower(f.Name), ".xml")
		if !word && !sheet && !presentation && !odf {
			continue
		}
		sheets++
		if sheets > 8 || out.Len() >= ExcerptBytes {
			truncated = true
			break
		}
		if sheet {
			out.WriteString(f.Name + "\n")
		}
		if odf {
			text, odfTrunc, err := extractOpenDocumentDetailed(f, ExcerptBytes-out.Len())
			if err != nil {
				return "", false, err
			}
			out.WriteString(text)
			if odfTrunc {
				truncated = true
			}
			continue
		}
		err := officeXML(f, func(n, value string) {
			if out.Len() >= ExcerptBytes {
				truncated = true
				return
			}
			switch n {
			case "p", "row", "br":
				if out.Len() > 0 {
					out.WriteByte('\n')
				}
			case "tc", "tab":
				if out.Len() > 0 {
					out.WriteByte('\t')
				}
			case "t", "v":
				clipped := Excerpt(value, ExcerptBytes-out.Len())
				if len(clipped) < len(value) {
					truncated = true
				}
				out.WriteString(clipped)
				if !wordDoc && out.Len() < ExcerptBytes {
					out.WriteByte('\t')
				}
			case "shared":
				i := parseIndex(value)
				if i >= 0 && i < len(shared) {
					clipped := Excerpt(shared[i], ExcerptBytes-out.Len())
					if len(clipped) < len(shared[i]) {
						truncated = true
					}
					out.WriteString(clipped)
					if out.Len() < ExcerptBytes {
						out.WriteByte('\t')
					}
				}
			}
		})
		if err != nil {
			return "", false, err
		}
	}
	if strings.TrimSpace(out.String()) == "" {
		return "", false, ErrNoLocalText
	}
	res := Excerpt(out.String(), ExcerptBytes)
	return res, truncated || len(res) < out.Len(), nil
}

func isWordXML(ext string) bool {
	return ext == ".docx" || ext == ".docm" || ext == ".dotx" || ext == ".dotm"
}

func isSpreadsheetXML(ext string) bool {
	return ext == ".xlsx" || ext == ".xlsm" || ext == ".xltx" || ext == ".xltm"
}

func isPresentationXML(ext string) bool {
	return ext == ".pptx" || ext == ".pptm" || ext == ".potx" || ext == ".potm"
}

func extractOpenDocumentDetailed(f *zip.File, limit int) (string, bool, error) {
	const xmlLimit = 16 << 20
	if f.UncompressedSize64 > xmlLimit {
		return "", false, ErrTooLarge
	}
	r, err := f.Open()
	if err != nil {
		return "", false, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, xmlLimit+1))
	if err != nil || len(b) > xmlLimit {
		return "", false, ErrTooLarge
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	var out strings.Builder
	paragraphDepth, cellDepth, rowDepth := 0, 0, 0
	truncated := false
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", false, ErrUnsupportedType
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			switch tok.Name.Local {
			case "p", "h":
				paragraphDepth++
			case "table-row":
				rowDepth++
				out.WriteByte('\n')
			case "table-cell":
				cellDepth++
			}
		case xml.CharData:
			if paragraphDepth > 0 {
				out.Write(tok)
			}
		case xml.EndElement:
			switch tok.Name.Local {
			case "p", "h":
				if paragraphDepth > 0 {
					paragraphDepth--
					out.WriteByte('\n')
				}
			case "table-cell":
				if cellDepth > 0 {
					cellDepth--
					out.WriteByte('\t')
				}
			case "table-row":
				if rowDepth > 0 {
					rowDepth--
					out.WriteByte('\n')
				}
			}
		}
		if out.Len() >= limit {
			truncated = true
			break
		}
	}
	res := Excerpt(out.String(), limit)
	return res, truncated || len(res) < out.Len(), nil
}

func extractRTFDetailed(data []byte) (string, bool) {
	var out strings.Builder
	truncated := false
	for i := 0; i < len(data); {
		c := data[i]
		switch c {
		case '{', '}':
			i++
		case '\\':
			i++
			if i >= len(data) {
				break
			}
			switch data[i] {
			case '\\', '{', '}':
				out.WriteByte(data[i])
				i++
			case '\'':
				if i+2 < len(data) {
					if b, err := strconv.ParseUint(string(data[i+1:i+3]), 16, 8); err == nil {
						out.WriteByte(byte(b))
					}
					i += 3
				} else {
					i = len(data)
				}
			default:
				if data[i] == '\n' || data[i] == '\r' {
					i++
					continue
				}
				start := i
				for i < len(data) && ((data[i] >= 'A' && data[i] <= 'Z') || (data[i] >= 'a' && data[i] <= 'z')) {
					i++
				}
				word := string(data[start:i])
				if i == start {
					control := data[i]
					i++
					switch control {
					case '~':
						out.WriteRune(' ')
					case '_':
						out.WriteRune('‑')
					case '*': // Optional destination marker.
					case '-': // Optional hyphen.
					default:
						out.WriteByte(control)
					}
					if out.Len() >= ExcerptBytes {
						truncated = true
						break
					}
					continue
				}
				neg := false
				if i < len(data) && data[i] == '-' {
					neg = true
					i++
				}
				numStart := i
				for i < len(data) && data[i] >= '0' && data[i] <= '9' {
					i++
				}
				arg := 0
				if i > numStart {
					arg, _ = strconv.Atoi(string(data[numStart:i]))
					if neg {
						arg = -arg
					}
				}
				if i < len(data) && data[i] == ' ' {
					i++
				}
				switch word {
				case "par", "line":
					out.WriteByte('\n')
				case "tab":
					out.WriteByte('\t')
				case "u":
					out.WriteRune(rune(uint16(arg)))
					if i < len(data) && data[i] == '?' {
						i++
					}
				case "bin":
					i = min(len(data), i+max(0, arg))
				}
			}
		default:
			if c >= 0x20 && c != 0x7f {
				out.WriteByte(c)
			}
			i++
		}
		if out.Len() >= ExcerptBytes {
			truncated = true
			break
		}
	}
	return strings.TrimSpace(strings.ToValidUTF8(out.String(), "�")), truncated
}

func extractArchiveTextDetailed(data []byte) (string, bool, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > 4096 {
		return "", false, ErrUnsupportedType
	}
	var out strings.Builder
	truncated := false
	for _, f := range z.File {
		if f.FileInfo().IsDir() || f.UncompressedSize64 > 2<<20 || !isTextArchiveMember(f.Name) {
			continue
		}
		if out.Len() >= ExcerptBytes {
			truncated = true
			break
		}
		r, err := f.Open()
		if err != nil {
			return "", false, ErrUnsupportedType
		}
		b, readErr := io.ReadAll(io.LimitReader(r, (2<<20)+1))
		_ = r.Close()
		if readErr != nil || len(b) > 2<<20 || bytes.ContainsRune(b, 0) || !utf8.Valid(b) {
			continue
		}
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		remaining := ExcerptBytes - out.Len()
		out.WriteString(Excerpt(f.Name+"\n", remaining))
		remaining = ExcerptBytes - out.Len()
		if remaining > 0 {
			extracted := extractTextFile(f.Name, b)
			clipped := Excerpt(extracted, remaining)
			if len(clipped) < len(extracted) || len(b) > ExcerptBytes {
				truncated = true
			}
			out.WriteString(clipped)
		}
		if out.Len() >= ExcerptBytes {
			truncated = true
			break
		}
	}
	if strings.TrimSpace(out.String()) == "" {
		return "", false, ErrNoLocalText
	}
	res := Excerpt(out.String(), ExcerptBytes)
	return res, truncated || len(res) < out.Len(), nil
}

func isTextArchiveMember(name string) bool {
	return filepath.IsLocal(name) && strings.Contains(".txt .md .markdown .rst .csv .tsv .json .jsonl .yaml .yml .toml .xml .html .htm .xhtml .go .py .js .ts .sql .sh .log .", strings.ToLower(filepath.Ext(name))+" ")
}

func parseIndex(s string) int {
	n := 0
	if len(s) == 0 || len(s) > 6 {
		return -1
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func officeXML(f *zip.File, visit func(string, string)) error {
	const limit = 16 << 20
	if f.UncompressedSize64 > limit {
		return ErrTooLarge
	}
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	bounded := &io.LimitedReader{R: r, N: limit + 1}
	d := xml.NewDecoder(bounded)
	var cellType, current string
	var value, entry strings.Builder
	inEntry := false
	for {
		token, err := d.Token()
		if err == io.EOF && bounded.N > 0 {
			return nil
		}
		if err != nil {
			return ErrUnsupportedType
		}
		switch t := token.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "c":
				cellType = ""
				for _, a := range t.Attr {
					if a.Name.Local == "t" {
						cellType = a.Value
					}
				}
			case "si":
				inEntry = true
				entry.Reset()
			case "t", "v":
				current = t.Name.Local
				value.Reset()
			case "tab", "br", "cr":
				visit(t.Name.Local, "")
			}
		case xml.CharData:
			if current != "" {
				value.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t", "v":
				switch {
				case inEntry:
					entry.WriteString(value.String())
				case current == "v" && cellType == "s":
					visit("shared", value.String())
				default:
					visit(current, value.String())
				}
				current = ""
			case "si":
				visit("si", entry.String())
				inEntry = false
			case "p", "row", "tc":
				visit(t.Name.Local, "")
			}
		}
	}
}

func extractTextFile(name string, data []byte) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".json":
		var compact bytes.Buffer
		if len(data) <= ExcerptBytes && json.Compact(&compact, data) == nil {
			return compact.String()
		}
	case ".csv":
		r := csv.NewReader(bytes.NewReader(data))
		r.FieldsPerRecord = -1
		var out strings.Builder
		w := csv.NewWriter(&out)
		for i := 0; i < 100; i++ {
			row, err := r.Read()
			if err == io.EOF {
				break
			}
			if err != nil {
				return Excerpt(string(data), ExcerptBytes)
			}
			if r.InputOffset() > ExcerptBytes {
				break
			}
			_ = w.Write(row)
		}
		w.Flush()
		if out.Len() > 0 {
			return Excerpt(out.String(), ExcerptBytes)
		}
	}
	return Excerpt(string(data), ExcerptBytes)
}

// VideoMetadata and VideoFrame use a seekable descriptor on POSIX or a private temp file on Windows.
func VideoMetadata(ctx context.Context, att Attachment, data []byte) (string, error) {
	format, err := videoDemuxer(att)
	if err != nil {
		return "", err
	}
	b, err := runVideo(ctx, data, ExcerptBytes, "ffprobe", func(fileArg string) []string {
		if fileArg != "" {
			return []string{"-v", "error", "-max_alloc", "67108864", "-protocol_whitelist", "file,pipe",
				"-f", format, "-show_entries", "format=duration:stream=codec_name,codec_type,width,height", "-of", "json", fileArg}
		}
		return []string{"-v", "error", "-max_alloc", "67108864", "-protocol_whitelist", "fd,pipe",
			"-f", format, "-fd", "0", "-show_entries", "format=duration:stream=codec_name,codec_type,width,height", "-of", "json", "fd:"}
	})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func VideoFrame(ctx context.Context, att Attachment, data []byte, timestamp string) ([]byte, error) {
	format, err := videoDemuxer(att)
	if err != nil {
		return nil, err
	}
	png, err := runVideo(ctx, data, 6<<20, "ffmpeg", func(fileArg string) []string {
		if fileArg != "" {
			return []string{"-v", "error", "-nostdin", "-max_alloc", "67108864", "-protocol_whitelist", "file,pipe",
				"-threads", "1", "-f", format, "-ss", timestamp, "-i", fileArg, "-map", "0:v:0", "-frames:v", "1",
				"-vf", "scale=960:960:force_original_aspect_ratio=decrease", "-c:v", "png", "-f", "image2pipe", "pipe:1"}
		}
		return []string{"-v", "error", "-nostdin", "-max_alloc", "67108864", "-protocol_whitelist", "fd,pipe",
			"-threads", "1", "-f", format, "-ss", timestamp, "-fd", "0", "-i", "fd:", "-map", "0:v:0", "-frames:v", "1",
			"-vf", "scale=960:960:force_original_aspect_ratio=decrease", "-c:v", "png", "-f", "image2pipe", "pipe:1"}
	})
	if err == nil && len(png) == 0 {
		err = errors.New("no video frame at the requested time")
	}
	return png, err
}

func runVideo(ctx context.Context, data []byte, limit int, binary string, buildArgs func(fileArg string) []string) ([]byte, error) {
	f, err := os.CreateTemp("", "akes-video-*")
	if err != nil {
		return nil, err
	}
	tempPath := f.Name()
	if runtime.GOOS == "windows" {
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			_ = os.Remove(tempPath)
			return nil, err
		}
		if err := f.Close(); err != nil {
			_ = os.Remove(tempPath)
			return nil, err
		}
		defer os.Remove(tempPath)
		return runExtractor(ctx, nil, limit, binary, buildArgs(tempPath)...)
	}
	defer f.Close()
	if err := os.Remove(tempPath); err != nil {
		return nil, err
	}
	if _, err := f.Write(data); err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return runExtractor(ctx, f, limit, binary, buildArgs("")...)
}

func videoDemuxer(att Attachment) (string, error) {
	switch att.MimeType {
	case "video/mp4", "video/quicktime", "video/3gpp":
		return "mov", nil
	case "video/webm", "video/x-matroska":
		return "matroska", nil
	case "video/x-msvideo":
		return "avi", nil
	}
	return "", ErrUnsupportedType
}
