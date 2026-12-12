package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
)

func postReaderJSON(t *testing.T, app *Application, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		existing, gErr := app.Users.GetByUsername(context.Background(), "admin")
		if gErr != nil {
			t.Fatalf("setup admin: %v %v", err, gErr)
		}
		u = existing
	}
	req = req.WithContext(domain.WithUser(req.Context(), u))
	rr := httptest.NewRecorder()
	switch path {
	case "/api/reader/fetch":
		app.handleReaderFetch(rr, req)
	case "/api/reader/translate":
		app.handleReaderTranslate(rr, req)
	case "/api/reader/summarize":
		app.handleReaderSummarize(rr, req)
	default:
		t.Fatalf("unknown path %s", path)
	}
	return rr
}

func TestHandleReaderFetchExternal(t *testing.T) {
	app := newTestApp(t)
	rr := postReaderJSON(t, app, "/api/reader/fetch", `{"url":"https://t.me/somechannel/1"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["external"] != true {
		t.Fatalf("telegram must open externally: %+v", got)
	}
}

func TestHandleReaderFetchRequiresURL(t *testing.T) {
	app := newTestApp(t)
	rr := postReaderJSON(t, app, "/api/reader/fetch", `{"url":""}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rr.Code)
	}
}

func TestHandleReaderTranslateRequiresText(t *testing.T) {
	app := newTestApp(t)
	rr := postReaderJSON(t, app, "/api/reader/translate", `{"text":""}`)
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (no provider in test)", rr.Code)
	}
}

func postReaderForm(t *testing.T, app *Application, path string, vals map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var sb strings.Builder
	first := true
	for k, v := range vals {
		if !first {
			sb.WriteString("&")
		}
		first = false
		sb.WriteString(k + "=" + v)
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(sb.String()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	u, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "ru", "dark")
	if err != nil {
		existing, gErr := app.Users.GetByUsername(context.Background(), "admin")
		if gErr != nil {
			t.Fatalf("setup admin: %v %v", err, gErr)
		}
		u = existing
	}
	req = req.WithContext(domain.WithUser(req.Context(), u))
	rr := httptest.NewRecorder()
	switch path {
	case "/api/reader/translate":
		app.handleReaderTranslate(rr, req)
	case "/api/reader/summarize":
		app.handleReaderSummarize(rr, req)
	default:
		t.Fatalf("unknown path %s", path)
	}
	return rr
}

func TestHandleReaderTranslateAcceptsForm(t *testing.T) {
	app := newTestApp(t)
	rr := postReaderForm(t, app, "/api/reader/translate", map[string]string{"text": "hello", "target_lang": "Russian"})
	if rr.Code == http.StatusBadRequest {
		t.Fatalf("form-encoded translate must not 400, got: %s", rr.Body.String())
	}
}

func TestHandleReaderSummarizeRequiresText(t *testing.T) {
	app := newTestApp(t)
	rr := postReaderJSON(t, app, "/api/reader/summarize", `{"text":""}`)
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (no provider in test)", rr.Code)
	}
}
