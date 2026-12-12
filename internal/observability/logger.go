package observability

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
)

// RotatingWriter writes logs to an active file and rotates when maxBytes is exceeded.
type RotatingWriter struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	keep     int
	file     *os.File
	written  int64
}

// NewRotatingWriter creates a rotating file writer.
func NewRotatingWriter(path string, maxBytes int64, keep int) (*RotatingWriter, error) {
	if maxBytes <= 0 {
		maxBytes = 10 * 1024 * 1024
	}
	if keep <= 0 {
		keep = 5
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	w := &RotatingWriter{
		path:     path,
		maxBytes: maxBytes,
		keep:     keep,
	}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *RotatingWriter) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil {
		w.written = info.Size()
	}
	w.file = f
	return nil
}

func (w *RotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	if w.written+int64(len(p)) > w.maxBytes {
		_ = w.rotate()
	}
	n, err := w.file.Write(p)
	w.written += int64(n)
	return n, err
}

func (w *RotatingWriter) rotate() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	for i := w.keep - 1; i >= 1; i-- {
		src := fmt.Sprintf("%s.%d", w.path, i)
		dst := fmt.Sprintf("%s.%d", w.path, i+1)
		_ = os.Rename(src, dst)
	}
	_ = os.Rename(w.path, w.path+".1")
	w.written = 0
	return w.open()
}

func (w *RotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file != nil {
		err := w.file.Close()
		w.file = nil
		return err
	}
	return nil
}

// Logger wraps slog.Logger with automatic secret redaction and correlation ID injection.
type Logger struct {
	base     *slog.Logger
	redactor *security.Redactor
	rotator  *RotatingWriter
}

// NewLogger constructs a structured JSON logger writing to stdout and optionally a rotating log file.
func NewLogger(logFilePath string, maxBytes int64, keep int, redactor *security.Redactor) (*Logger, error) {
	if redactor == nil {
		redactor = security.NewRedactor()
	}
	var writers []io.Writer
	writers = append(writers, os.Stdout)
	var rot *RotatingWriter
	if logFilePath != "" {
		var err error
		rot, err = NewRotatingWriter(logFilePath, maxBytes, keep)
		if err != nil {
			return nil, err
		}
		writers = append(writers, rot)
	}
	mw := io.MultiWriter(writers...)
	handler := slog.NewJSONHandler(mw, &slog.HandlerOptions{
		Level: logLevelFromEnv(),
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Value.Kind() == slog.KindString {
				a.Value = slog.StringValue(redactor.Redact(a.Value.String()))
			} else if a.Value.Kind() == slog.KindAny {
				if err, ok := a.Value.Any().(error); ok && err != nil {
					a.Value = slog.StringValue(redactor.Redact(err.Error()))
				}
			}
			return a
		},
	})
	return &Logger{
		base:     slog.New(handler),
		redactor: redactor,
		rotator:  rot,
	}, nil
}

// logLevelFromEnv resolves the slog level from AKES_LOG_LEVEL
// (debug/info/warn/error, default info). Debug stays off unless asked.
func logLevelFromEnv() slog.Level {
	switch logLevelName() {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func logLevelName() string {
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("AKES_LOG_LEVEL"))); v {
	case "debug", "info", "warn", "warning", "error":
		if v == "warning" {
			return "warn"
		}
		return v
	default:
		return "info"
	}
}

// WithContext attaches correlation_id from ctx if present.
func (l *Logger) WithContext(ctx context.Context) *slog.Logger {
	if cid := domain.CorrelationID(ctx); cid != "" {
		return l.base.With("correlation_id", cid)
	}
	return l.base
}

// Debug logs a debug event. Disabled by default; set AKES_LOG_LEVEL=debug.
func (l *Logger) Debug(ctx context.Context, msg string, args ...any) {
	l.WithContext(ctx).Debug(l.redactor.Redact(msg), args...)
}

// Info logs an info event.
func (l *Logger) Info(ctx context.Context, msg string, args ...any) {
	l.WithContext(ctx).Info(l.redactor.Redact(msg), args...)
}

// Warn logs a warning event.
func (l *Logger) Warn(ctx context.Context, msg string, args ...any) {
	l.WithContext(ctx).Warn(l.redactor.Redact(msg), args...)
}

// Error logs an error event.
func (l *Logger) Error(ctx context.Context, msg string, args ...any) {
	l.WithContext(ctx).Error(l.redactor.Redact(msg), args...)
}

// Close closes the underlying rotating file if opened.
func (l *Logger) Close() error {
	if l.rotator != nil {
		return l.rotator.Close()
	}
	return nil
}
