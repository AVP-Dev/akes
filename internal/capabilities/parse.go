package capabilities

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"time"

	"github.com/AVP-Dev/akes/internal/providerhttp"
)

func ParsePage(ctx context.Context, client *http.Client, endpoint, key, mime string, data []byte, maxTokens int) (string, int, error) {
	if mime != "image/jpeg" && mime != "image/png" {
		return "", 0, errors.New("document parser requires a PNG or JPEG page")
	}
	var payload bytes.Buffer
	w := multipart.NewWriter(&payload)
	page := make(textproto.MIMEHeader)
	page.Set("Content-Disposition", `form-data; name="document"; filename="page"`)
	page.Set("Content-Type", mime)
	part, err := w.CreatePart(page)
	if err != nil {
		return "", 0, err
	}
	if _, err = part.Write(data); err != nil {
		return "", 0, err
	}
	options := make(textproto.MIMEHeader)
	options.Set("Content-Disposition", `form-data; name="options"`)
	options.Set("Content-Type", "application/json")
	part, err = w.CreatePart(options)
	if err != nil {
		return "", 0, err
	}
	if _, err = fmt.Fprintf(part, `{"decoding":{"max_output_tokens":%d}}`, maxTokens); err != nil {
		return "", 0, err
	}
	if err = w.Close(); err != nil {
		return "", 0, err
	}
	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload.Bytes()))
		if err != nil {
			return "", 0, err
		}
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.Header.Set("Accept", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", 0, err
		}
		if resp.StatusCode == http.StatusOK {
			var result struct {
				Content *string
				Usage   struct {
					Output int `json:"output_tokens"`
				}
			}
			err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result)
			_ = resp.Body.Close()
			if err != nil || result.Content == nil {
				return "", 0, errors.New("document endpoint returned no valid extraction")
			}
			return *result.Content, result.Usage.Output, nil
		}
		_ = resp.Body.Close()
		if attempt == 2 || (resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500) {
			return "", 0, fmt.Errorf("document endpoint HTTP %d", resp.StatusCode)
		}
		delay := max(providerhttp.RetryAfter(resp.Header.Get("Retry-After")), 250*time.Millisecond<<attempt)
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return "", 0, ctx.Err()
		case <-t.C:
		}
	}
	return "", 0, errors.New("document endpoint exhausted retries")
}
