package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/terminal"
)

func TestBrowserChat(t *testing.T) {
	if os.Getenv("AKES_BROWSER_TEST") != "1" {
		t.Skip("run with AKES_BROWSER_TEST=1 and install tests/browser dependencies")
	}
	app := newTestApp(t)
	user, err := app.Users.CreateFirstAdmin(context.Background(), "admin", "hash", "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithUser(context.Background(), user)
	chat, err := app.Conversation.CreateConversation(ctx, "", "Browser streaming", "en")
	if err != nil {
		t.Fatal(err)
	}
	approvals, err := app.Conversation.CreateConversation(ctx, "", "Browser approvals", "en")
	if err != nil {
		t.Fatal(err)
	}
	session, err := app.Web.Sessions().Create(ctx, user.ID, "browser-test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	var actionExecutions atomic.Int32
	app.TerminalActions.SetCommandRunner(func(_ context.Context, _, command string, args []string) (string, int, error) {
		actionExecutions.Add(1)
		if command != "pwd" || len(args) != 0 {
			return "", -1, fmt.Errorf("unexpected fixture command")
		}
		return "browser action executed", 0, nil
	})
	approve := app.TerminalActions.Create(user.ID, approvals.ID, "pwd", nil, "Browser approval", terminal.ClassifyCommandRisk("pwd", nil))
	deny := app.TerminalActions.Create(user.ID, approvals.ID, "whoami", nil, "Browser denial", terminal.ClassifyCommandRisk("whoami", nil))
	if approve == nil || deny == nil {
		t.Fatal("fixture approval was not created")
	}

	tail, finish := make(chan struct{}), make(chan struct{})
	releaseTail := sync.OnceFunc(func() { close(tail) })
	releaseFinish := sync.OnceFunc(func() { close(finish) })
	llmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Alpha \"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-tail:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Beta\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-finish:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer llmServer.Close()
	app.cfgMu.Lock()
	app.Config.Execution.AllowedLocalEndpoints = []string{llmServer.URL}
	app.cfgMu.Unlock()
	conn, err := app.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "Browser test provider", Kind: "local", BaseURL: llmServer.URL + "/v1", ModelID: "browser-model", AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Providers.SetRoleProfile(ctx, "user", "", "conversation", conn.ID, "browser-model", ""); err != nil {
		t.Fatal(err)
	}

	var firstDelta, resumeID atomic.Value
	handler := app.Web.Handler()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /__browser/tail", func(w http.ResponseWriter, r *http.Request) {
		releaseTail()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__browser/finish", func(w http.ResponseWriter, r *http.Request) {
		releaseFinish()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/conversations/"+chat.ID+"/stream", func(w http.ResponseWriter, r *http.Request) {
		if last := r.Header.Get("Last-Event-ID"); last != "" {
			resumeID.Store(last)
			replay, _ := firstDelta.Load().(string)
			tap := &browserStreamTap{ResponseWriter: w, replayOnce: replay}
			handler.ServeHTTP(tap, r)
			return
		}
		streamCtx, cancel := context.WithCancel(r.Context())
		defer cancel()
		tap := &browserStreamTap{ResponseWriter: w, cut: func(frame string) {
			firstDelta.Store(frame)
			cancel()
		}}
		handler.ServeHTTP(tap, r.WithContext(streamCtx))
	})
	mux.Handle("/", handler)
	server := httptest.NewServer(mux)
	defer server.Close()
	defer releaseFinish()
	defer releaseTail()

	browserCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(browserCtx, "node", filepath.Join("..", "..", "tests", "browser", "chat.cjs"))
	cmd.Env = append(os.Environ(),
		"AKES_BROWSER_URL="+server.URL,
		"AKES_BROWSER_SESSION="+session.Token,
		"AKES_BROWSER_CHAT="+chat.ID,
		"AKES_BROWSER_APPROVALS="+approvals.ID,
		"AKES_BROWSER_APPROVE_ID="+approve.ID,
		"AKES_BROWSER_DENY_ID="+deny.ID,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("browser test failed: %v\n%s", err, output)
	}
	t.Log(string(output))
	replayed, _ := firstDelta.Load().(string)
	cursor, _ := resumeID.Load().(string)
	if cursor == "" || !strings.HasPrefix(replayed, "id: "+cursor+"\n") {
		t.Fatalf("browser must resume from the last received event, got cursor %q and frame %q", cursor, replayed)
	}
	if got := actionExecutions.Load(); got != 1 {
		t.Fatalf("expected just the approved action to execute, got %d", got)
	}
	if got := app.TerminalActions.Get(deny.ID); got == nil || got.Status != "rejected" {
		t.Fatalf("denial did not persist: %+v", got)
	}
}

type browserStreamTap struct {
	http.ResponseWriter
	cut        func(frame string)
	replayOnce string
	closed     bool
}

func (w *browserStreamTap) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *browserStreamTap) Flush() { w.ResponseWriter.(http.Flusher).Flush() }

func (w *browserStreamTap) Write(frame []byte) (int, error) {
	if w.closed {
		return 0, io.ErrClosedPipe
	}
	n, err := w.ResponseWriter.Write(frame)
	if err != nil {
		return n, err
	}
	if w.replayOnce != "" && strings.HasPrefix(string(frame), ": connected") {
		_, err = io.WriteString(w.ResponseWriter, w.replayOnce)
		w.replayOnce = ""
	}
	if w.cut != nil && strings.Contains(string(frame), `"type":"progress"`) {
		w.Flush()
		w.cut(string(frame))
		w.closed = true
	}
	return n, err
}
