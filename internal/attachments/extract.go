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
	switch att.Kind {
	case "text":
		return extractTextFile(att.SafeName, data), nil
	case "document":
		switch strings.ToLower(filepath.Ext(att.SafeName)) {
		case ".docx", ".xlsx":
			return extractOffice(data, filepath.Ext(strings.ToLower(att.SafeName)))
		}
	}
	return "", ErrNoLocalText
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

func extractOffice(data []byte, ext string) (string, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > 2048 {
		return "", ErrUnsupportedType
	}
	var out strings.Builder
	var shared []string
	for _, f := range z.File {
		if ext == ".xlsx" && f.Name == "xl/sharedStrings.xml" {
			err := officeXML(f, func(n string, text string) {
				if n == "si" {
					shared = append(shared, text)
				}
			})
			if err != nil {
				return "", err
			}
		}
	}
	sheets := 0
	for _, f := range z.File {
		word := ext == ".docx" && (strings.EqualFold(f.Name, "word/document.xml") || strings.EqualFold(f.Name, "word/document2.xml"))
		sheet := ext == ".xlsx" && strings.HasPrefix(f.Name, "xl/worksheets/sheet") && strings.HasSuffix(f.Name, ".xml")
		if !word && !sheet {
			continue
		}
		sheets++
		if sheets > 8 || out.Len() >= ExcerptBytes {
			break
		}
		if sheet {
			out.WriteString(f.Name + "\n")
		}
		err := officeXML(f, func(n, value string) {
			if out.Len() >= ExcerptBytes {
				return
			}
			switch n {
			case "p", "row":
				out.WriteByte('\n')
			case "t", "v":
				out.WriteString(Excerpt(value, ExcerptBytes-out.Len()))
				out.WriteByte('\t')
			case "shared":
				i := parseIndex(value)
				if i >= 0 && i < len(shared) {
					out.WriteString(Excerpt(shared[i], ExcerptBytes-out.Len()))
					out.WriteByte('\t')
				}
			}
		})
		if err != nil {
			return "", err
		}
	}
	if strings.TrimSpace(out.String()) == "" {
		return "", ErrNoLocalText
	}
	return Excerpt(out.String(), ExcerptBytes), nil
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
	const limit = 1 << 20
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
			case "p", "row":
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

// VideoMetadata and VideoFrame use a seekable descriptor. The process can
// access only that descriptor and its output pipe, including for MP4 seeking.
func VideoMetadata(ctx context.Context, att Attachment, data []byte) (string, error) {
	format, err := videoDemuxer(att)
	if err != nil {
		return "", err
	}
	b, err := runVideo(ctx, data, ExcerptBytes, "ffprobe", "-v", "error", "-max_alloc", "67108864", "-protocol_whitelist", "fd,pipe",
		"-f", format, "-fd", "0", "-show_entries", "format=duration:stream=codec_name,codec_type,width,height", "-of", "json", "fd:")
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
	png, err := runVideo(ctx, data, 6<<20, "ffmpeg", "-v", "error", "-nostdin", "-max_alloc", "67108864", "-protocol_whitelist", "fd,pipe",
		"-threads", "1", "-f", format, "-ss", timestamp, "-fd", "0", "-i", "fd:", "-map", "0:v:0", "-frames:v", "1",
		"-vf", "scale=960:960:force_original_aspect_ratio=decrease", "-c:v", "png", "-f", "image2pipe", "pipe:1")
	if err == nil && len(png) == 0 {
		err = errors.New("no video frame at the requested time")
	}
	return png, err
}

func runVideo(ctx context.Context, data []byte, limit int, binary string, args ...string) ([]byte, error) {
	f, err := os.CreateTemp("", "akes-video-*")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := os.Remove(f.Name()); err != nil {
		return nil, err
	}
	if _, err := f.Write(data); err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return runExtractor(ctx, f, limit, binary, args...)
}

func videoDemuxer(att Attachment) (string, error) {
	switch att.MimeType {
	case "video/mp4":
		return "mov", nil
	case "video/webm":
		return "matroska", nil
	}
	return "", ErrUnsupportedType
}
