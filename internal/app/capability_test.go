package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AVP-Dev/akes/internal/capabilities"
	"github.com/AVP-Dev/akes/internal/conversation"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/providers"
	"github.com/AVP-Dev/akes/internal/storage"
)

func pipelineUser(t *testing.T, a *Application, name string) context.Context {
	t.Helper()
	u, err := a.Users.CreateUser(context.Background(), name, domain.RoleUser, "mock-password-hash", false, "en", "dark")
	if err != nil {
		t.Fatal(err)
	}
	return domain.WithUser(context.Background(), u)
}

func TestPipelineSettingsIsolationAndRestart(t *testing.T) {
	a := newTestApp(t)
	alice := pipelineUser(t, a, "pipeline-alice")
	bob := pipelineUser(t, a, "pipeline-bob")
	defaults, err := capabilities.Load(alice, a.Store.DB())
	if err != nil || defaults.Allows("inherit") || defaults.Allows("on") {
		t.Fatalf("unexpected automatic opt-in: %+v %v", defaults, err)
	}
	preset := capabilities.NVIDIAFree()
	if preset.Version < 1 || preset.Slots[capabilities.Vision].Adapter != "chat-vision" || preset.Slots[capabilities.Document].Adapter != "nvidia-parse" {
		t.Fatalf("incorrect embedded catalog: %+v", preset)
	}
	post := func(ctx context.Context, fields url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/settings/capabilities", strings.NewReader(fields.Encode())).WithContext(ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		a.handlePipelineSettings(w, req)
		return w
	}
	if w := post(alice, url.Values{"action": {"preset"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("preset activated with no key: %d", w.Code)
	}
	conn, err := a.Providers.CreateConnection(alice, providers.CreateConnectionInput{
		Name: "Cloud", Kind: "cloud_api", BaseURL: "https://example.test/v1", ModelID: "chosen-chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	fields := url.Values{"action": {"save_slot"}, "operation": {"vision"}, "connection_id": {conn.ID}, "model_id": {"manual-vision"}, "slot_enabled": {"on"}}
	if w := post(bob, fields); w.Code != http.StatusBadRequest {
		t.Fatalf("cross-user assignment status=%d", w.Code)
	}
	if w := post(alice, fields); w.Code != http.StatusSeeOther {
		t.Fatalf("manual override: %d %s", w.Code, w.Body)
	}
	for _, enabled := range []string{"on", "", "on"} {
		if w := post(alice, url.Values{"action": {"controls"}, "enabled": {enabled}, "inherit_default": {"on"}}); w.Code != http.StatusSeeOther {
			t.Fatalf("controls: %d", w.Code)
		}
		s, err := capabilities.Load(alice, a.Store.DB())
		if err != nil || s.Allows("on") != (enabled == "on") || s.Allows("off") || s.Overrides[capabilities.Vision].ModelID != "manual-vision" {
			t.Fatalf("toggle lost settings: %+v %v", s, err)
		}
	}
	if err := capabilities.Change(alice, a.Store.DB(), func(s *capabilities.Settings) {
		s.Preset, s.Version = preset.ID, preset.Version+1
		s.Recommended[capabilities.Vision] = preset.Slots[capabilities.Vision].Slot
	}); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(a.Store.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reloaded, err := capabilities.Load(alice, db.DB())
	if err != nil || reloaded.Version != preset.Version+1 {
		t.Fatalf("settings did not survive reopening SQLite: %+v %v", reloaded, err)
	}
	slot, fromPreset := a.assignedSlot(alice, reloaded, capabilities.Vision, "", "")
	if fromPreset || slot.ModelID != "manual-vision" {
		t.Fatalf("updated catalog displaced manual choice: %+v", slot)
	}
	if err := a.Providers.SetEnabled(alice, conn.ID, false); err != nil {
		t.Fatal(err)
	}
	v := a.capabilitySettingsView(alice, []providers.Connection{})
	if v.Rows[0].Status != "disconnected" || v.Rows[0].Slot.ConnectionID != conn.ID {
		t.Fatalf("disabled connection lost assignment or status: %+v", v.Rows[0])
	}
	if s, _ := capabilities.Load(bob, db.DB()); s.Enabled || len(s.Overrides) > 0 {
		t.Fatalf("settings crossed user boundary: %+v", s)
	}
	if err := a.Providers.SetEnabled(alice, conn.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := a.Providers.SetRoleProfile(alice, "user", "", "conversation", conn.ID, "chosen-chat", ""); err != nil {
		t.Fatal(err)
	}
	if w := post(alice, url.Values{"action": {"controls"}, "enabled": {"on"}, "local_only": {"on"}, "inherit_default": {"on"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("local-only settings: %d", w.Code)
	}
	conv, err := a.Conversation.CreateConversation(alice, "", "Privacy", "en")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Conversation.RunTurn(alice, conv.ID, "local-only privacy test", nil); err == nil || !strings.Contains(err.Error(), "local-only mode requires") {
		t.Fatalf("remote chat connection was not rejected by local-only policy: %v", err)
	}
	if presetConnection(providers.Connection{Enabled: true, IsPaid: true, HasCredential: true, ProviderPreset: preset.Provider, BaseURL: preset.BaseURL}, preset) {
		t.Fatal("free profile accepted a paid connection")
	}

}

func TestPipelineUsesSeparateModelsCachesAndKeepsSnapshot(t *testing.T) {
	a := newTestApp(t)
	ctx := pipelineUser(t, a, "pipeline-runtime")
	var chatHits, visionHits atomic.Int64
	var followUpTool atomic.Bool
	var uploadedID atomic.Value
	var analyzeStarted = make(chan struct{}, 1)
	var unblockVision = make(chan struct{})
	defer close(unblockVision)
	mainRequests := make(chan struct {
		model string
		query string
	}, 16)
	chat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Model    string
			Messages json.RawMessage
			Tools    json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		chatHits.Add(1)
		mainRequests <- struct {
			model string
			query string
		}{b.Model, string(b.Messages)}
		if followUpTool.CompareAndSwap(true, false) && strings.Contains(string(b.Tools), "analyze_image") {
			args, _ := json.Marshal(map[string]string{"attachment_id": uploadedID.Load().(string), "question": "Read the corner"})
			payload, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "id": "call-1", "type": "function", "function": map[string]string{"name": "analyze_image", "arguments": string(args)},
			}}}, "finish_reason": "tool_calls"}}})
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
			return
		}
		fmt.Fprintf(w, "data: {\"model\":%q,\"choices\":[{\"delta\":{\"content\":\"chat answer\"}}]}\n\ndata: [DONE]\n\n", b.Model)
	}))
	defer chat.Close()
	vision := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Model    string
			Messages json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		hit := visionHits.Add(1)
		if !strings.Contains(string(b.Messages), "image_url") || b.Model != "special-vision" {
			t.Errorf("wrong vision request: %s", b.Model)
		}
		if hit == 1 {
			analyzeStarted <- struct{}{}
			select {
			case <-unblockVision:
			case <-time.After(5 * time.Second):
				t.Error("timed out waiting for model switch")
			}
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"cached observation"}}]}`)
	}))
	defer vision.Close()
	a.cfgMu.Lock()
	a.Config.Execution.AllowedLocalEndpoints = []string{chat.URL, vision.URL}
	a.cfgMu.Unlock()
	conn := func(name, addr, model, kind string) providers.Connection {
		t.Helper()
		c, err := a.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
			Name: name, Kind: kind, BaseURL: addr + "/v1", ModelID: model, AllowPrivateNetwork: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	main := conn("Chat", chat.URL, "chat-one", "local")
	special := conn("Special", vision.URL, "connection-default", "local")
	if err := a.Providers.SetRoleProfile(ctx, "user", "", "conversation", main.ID, "chat-one", ""); err != nil {
		t.Fatal(err)
	}
	conv, err := a.Conversation.CreateConversation(ctx, "", "Capability test", "en")
	if err != nil {
		t.Fatal(err)
	}
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aau0AAAAASUVORK5CYII=")
	image, err := a.Attachments.Save(ctx, conv.ID, "", "image.png", strings.NewReader(string(png)))
	if err != nil {
		t.Fatal(err)
	}
	uploadedID.Store(image.ID)
	txt, err := a.Attachments.Save(ctx, conv.ID, "", "report.txt", strings.NewReader("local evidence"))
	if err != nil {
		t.Fatal(err)
	}
	if err := capabilities.Change(ctx, a.Store.DB(), func(s *capabilities.Settings) {
		s.Enabled = true
		s.Overrides[capabilities.Vision] = capabilities.Slot{Enabled: true, ConnectionID: special.ID, ModelID: "special-vision", Adapter: "chat-vision", Binding: capabilityBinding(special), Verified: "mock", MaxOutput: 512}
		s.Overrides[capabilities.Translation] = capabilities.Slot{Enabled: false, ConnectionID: special.ID, ModelID: "special-vision", Adapter: "chat-translation"}
	}); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		msg conversation.StoredMessage
		err error
	}
	done := make(chan answer, 1)
	go func() {
		m, e := a.Conversation.RunTurn(ctx, conv.ID, "Summarize", []string{image.ID, txt.ID})
		done <- answer{m, e}
	}()
	select {
	case <-analyzeStarted:
		if chatHits.Load() != 0 {
			t.Fatal("main model started before Vision completed")
		}
	case early := <-done:
		t.Fatalf("turn ended before Vision ran: %+v %v", early.msg, early.err)
	case <-time.After(5 * time.Second):
		t.Fatal("Vision request did not start")
	}
	if err := a.Providers.SetRoleProfile(ctx, "conversation", conv.ID, "conversation", main.ID, "chat-two", ""); err != nil {
		t.Fatal(err)
	}
	unblockVision <- struct{}{}
	first := <-done
	if first.err != nil || first.msg.ModelID != "chat-one" {
		t.Fatalf("active turn changed its model: %+v %v", first.msg, first.err)
	}
	request := <-mainRequests
	if !strings.Contains(request.query, "cached observation") || !strings.Contains(request.query, "local evidence") || strings.Contains(request.query, "image_url") {
		t.Fatalf("main model did not get local and specialized text evidence: %s", request.query)
	}
	second, err := a.Conversation.RunTurn(ctx, conv.ID, "Summarize", []string{image.ID, txt.ID})
	if err != nil || second.ModelID != "chat-two" || visionHits.Load() != 1 {
		t.Fatalf("cache or next-turn model selection failed: %+v %v hits=%d", second, err, visionHits.Load())
	}
	<-mainRequests
	followUpTool.Store(true)
	third, err := a.Conversation.RunTurn(ctx, conv.ID, "What does the corner say?", nil)
	if err != nil || third.Content != "chat answer" || visionHits.Load() != 2 || chatHits.Load() != 4 {
		t.Fatalf("history reanalysis did not run via registry: %+v %v vision=%d chat=%d", third, err, visionHits.Load(), chatHits.Load())
	}
	if request := <-mainRequests; !strings.Contains(request.query, "cached observation") {
		t.Fatalf("follow-up lacked historical extraction: %s", request.query)
	}
	<-mainRequests
	if err := capabilities.Change(ctx, a.Store.DB(), func(s *capabilities.Settings) {
		slot := s.Overrides[capabilities.Vision]
		slot.Enabled = false
		s.Overrides[capabilities.Vision] = slot
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Conversation.RunTurn(ctx, conv.ID, "Look again", []string{image.ID}); err != nil || visionHits.Load() != 2 {
		t.Fatalf("disabled slot dispatched: %v hits=%d", err, visionHits.Load())
	}
	if request := <-mainRequests; !strings.Contains(request.query, "processing is disabled") {
		t.Fatalf("unavailable operation status missing: %s", request.query)
	}
	if err := a.Conversation.DeleteConversation(ctx, conv.ID); err != nil {
		t.Fatal(err)
	}
	var results int
	if err := a.Store.DB().QueryRow(`SELECT COUNT(*) FROM capability_results WHERE conversation_id=?`, conv.ID).Scan(&results); err != nil || results != 0 {
		t.Fatalf("derived results remained after deletion: %d %v", results, err)
	}
}

func TestPipelineASRAndTranslationAdapters(t *testing.T) {
	a := newTestApp(t)
	ctx := pipelineUser(t, a, "pipeline-adapters")
	var transcribe, translate atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/audio/transcriptions":
			transcribe.Add(1)
			if err := r.ParseMultipartForm(1 << 20); err != nil || r.FormValue("model") != "multi-capability" {
				t.Errorf("invalid ASR request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"text":"transcript"}`)
		case "/v1/chat/completions":
			translate.Add(1)
			var body struct {
				Model    string
				Messages json.RawMessage
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "multi-capability" || !strings.Contains(string(body.Messages), "Russian") {
				t.Errorf("invalid translation request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"перевод"}}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	a.cfgMu.Lock()
	a.Config.Execution.AllowedLocalEndpoints = []string{api.URL}
	a.cfgMu.Unlock()
	conn, err := a.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "Compatible", Kind: "local", BaseURL: api.URL + "/v1", ModelID: "unused-default", AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	asr := capabilities.Slot{Enabled: true, ConnectionID: conn.ID, Adapter: "openai-asr", ModelID: "multi-capability", MaxOutput: 512}
	translation := asr
	translation.Adapter = "chat-translation"
	if got := a.checkCapability(ctx, capabilities.ASR, conn, asr); got.Verified == "" {
		t.Fatal("compatible ASR probe failed")
	}
	if got := a.checkCapability(ctx, capabilities.Translation, conn, translation); got.Verified == "" {
		t.Fatal("compatible translation probe failed")
	}
	if got := a.checkCapability(ctx, capabilities.Vision, conn, translation); got.Verified != "" {
		t.Fatal("translation adapter was incorrectly verified as vision")
	}
	if transcribe.Load() != 1 || translate.Load() != 1 {
		t.Fatalf("asr=%d translation=%d", transcribe.Load(), translate.Load())
	}
}

func TestCapabilitySettingsRenderAndModeRequireCSRF(t *testing.T) {
	a := newTestApp(t)
	ctx := pipelineUser(t, a, "pipeline-settings")
	session, err := a.Web.Sessions().Create(ctx, domain.UserIDFromContext(ctx), "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	conv, err := a.Conversation.CreateConversation(ctx, "", "UI", "en")
	if err != nil {
		t.Fatal(err)
	}
	handler := a.Web.Handler()
	check := func(method, path, lang, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "akes_session", Value: session.Token})
		r.AddCookie(&http.Cookie{Name: "akes_lang", Value: lang})
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, lang := range []string{"en", "ru"} {
		w := check(http.MethodGet, "/settings", lang, "")
		label := "Photo, PDF &amp; Video Processing"
		if lang == "ru" {
			label = "Анализ фото, PDF и видео"
		}
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), label) {
			t.Fatalf("settings did not render %s capability controls: %d", lang, w.Code)
		}
	}
	path := "/conversations/" + conv.ID + "/pipeline"
	if w := check(http.MethodPost, path, "en", "mode=off"); w.Code != http.StatusForbidden {
		t.Fatalf("mode mutation without CSRF token returned %d", w.Code)
	}
	body := url.Values{"mode": {"off"}, "csrf_token": {session.CSRFToken}}.Encode()
	if w := check(http.MethodPost, path, "en", body); w.Code != http.StatusSeeOther {
		t.Fatalf("mode mutation returned %d", w.Code)
	}
	updated, err := a.Conversation.GetConversation(ctx, conv.ID)
	if err != nil || updated.PipelineMode != "off" {
		t.Fatalf("conversation mode %+v %v", updated, err)
	}
}

func TestG8PlainChatAndToolPolicyMatrix(t *testing.T) {
	a := newTestApp(t)
	ctx := pipelineUser(t, a, "g8-policy")
	var calls atomic.Int64
	var nonStream atomic.Int64
	toolNames := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var wire struct {
			Stream bool
			Model  string
			Tools  json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&wire)
		if !wire.Stream || wire.Model != "primary-text" || r.URL.Path != "/v1/chat/completions" {
			nonStream.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		toolNames <- string(wire.Tools)
		fmt.Fprint(w, "data: {\"model\":\"primary-text\",\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	a.cfgMu.Lock()
	a.Config.Execution.AllowedLocalEndpoints = []string{server.URL}
	a.cfgMu.Unlock()
	main, err := a.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "Main", Kind: "local", ProviderPreset: "custom_local", BaseURL: server.URL + "/v1", ModelID: "primary-text", AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"conversation", "memory"} {
		if err := a.Providers.SetRoleProfile(ctx, "user", "", role, main.ID, main.ModelID, ""); err != nil {
			t.Fatal(err)
		}
	}
	special, err := a.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "NVIDIA", Kind: "cloud_api", ProviderPreset: "nvidia", BaseURL: "https://integrate.api.nvidia.com/v1", SecretValue: "mock-nvidia-test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	p := capabilities.NVIDIAFree()
	v := p.Slots[capabilities.Translation].Slot
	v.ConnectionID, v.Verified, v.Binding = special.ID, "mock-verified", capabilityBinding(special)
	for _, tc := range []struct {
		name                         string
		enabled, web, local, manual  bool
		expectWeb, expectTranslation bool
	}{
		{"on and web on", true, true, false, false, true, true},
		{"on and web off", true, false, false, false, false, true},
		{"off and web on", false, true, false, false, true, false},
		{"local mode", true, true, true, false, false, false},
		{"manual override restores local slot", true, true, true, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := capabilities.Change(ctx, a.Store.DB(), func(s *capabilities.Settings) {
				s.Enabled, s.LocalOnly = tc.enabled, tc.local
				s.Preset, s.Version, s.ConnectionID = p.ID, p.Version, special.ID
				s.Recommended[capabilities.Translation] = v
				clear(s.Overrides)
				if tc.manual {
					override := v
					override.ConnectionID, override.ModelID, override.Binding = main.ID, "manual-local-translation", capabilityBinding(main)
					s.Overrides[capabilities.Translation] = override
				}
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := a.Store.DB().ExecContext(ctx, `INSERT INTO user_settings(user_id,key,value_json,updated_at) VALUES(?,'tools.web_enabled',?,?)
			  ON CONFLICT(user_id,key) DO UPDATE SET value_json=excluded.value_json`, domain.UserIDFromContext(ctx), fmt.Sprint(tc.web), "now"); err != nil {
				t.Fatal(err)
			}
			conv, err := a.Conversation.CreateConversation(ctx, "", "Matrix", "en")
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "on and web on" {
				for i := 0; i < 8; i++ {
					role := "user"
					if i%2 == 1 {
						role = "assistant"
					}
					if _, err := a.Conversation.AppendMessage(ctx, conversation.StoredMessage{Conversation: conv.ID, Role: role, Content: strings.Repeat("long history ", 3000)}); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := calls.Load()
			answer, err := a.Conversation.RunTurn(ctx, conv.ID, "Hello", nil)
			if err != nil || answer.Content != "answer" {
				t.Fatalf("chat: %+v %v", answer, err)
			}
			offered := <-toolNames
			if strings.Contains(offered, "web_search") != tc.expectWeb || strings.Contains(offered, "translate_text") != tc.expectTranslation {
				t.Fatalf("wrong available tools: %s", offered)
			}
			if calls.Load() != before+1 || nonStream.Load() != 0 {
				t.Fatalf("a plain text turn sent %d model requests", calls.Load()-before)
			}
		})
	}
	if err := a.Conversation.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 5 || nonStream.Load() != 0 {
		t.Fatalf("unexpected background or routing request: count=%d extra=%d", calls.Load(), nonStream.Load())
	}
}

func TestG8ChatCatalogAndStatusAreReadOnlyOnOpen(t *testing.T) {
	a := newTestApp(t)
	ctx := pipelineUser(t, a, "g8-views")
	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"data":[{"id":"main-chat"},{"id":"manually-assigned"},{"id":"generic-embed-8b"}]}`)
	}))
	defer server.Close()
	a.cfgMu.Lock()
	a.Config.Execution.AllowedLocalEndpoints = []string{server.URL}
	a.cfgMu.Unlock()
	conn, err := a.Providers.CreateConnection(ctx, providers.CreateConnectionInput{
		Name: "Mock NVIDIA", Kind: "local", ProviderPreset: "nvidia", BaseURL: server.URL + "/v1", ModelID: "main-chat", AllowPrivateNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	v := capabilities.Slot{Enabled: true, ConnectionID: conn.ID, ModelID: "manually-assigned", Adapter: "chat-vision", Verified: "mock", Binding: capabilityBinding(conn)}
	if err := capabilities.Change(ctx, a.Store.DB(), func(s *capabilities.Settings) {
		s.Enabled = true
		s.Overrides[capabilities.Vision] = v
		unverified := v
		unverified.Verified, unverified.Adapter = "", "nvidia-parse"
		s.Overrides[capabilities.Document] = unverified
		disabled := v
		disabled.Enabled, disabled.Adapter = false, "openai-asr"
		s.Overrides[capabilities.ASR] = disabled
		disconnected := v
		disconnected.ConnectionID, disconnected.Adapter = "missing", "chat-translation"
		s.Overrides[capabilities.Translation] = disconnected
	}); err != nil {
		t.Fatal(err)
	}
	p := capabilities.NVIDIAFree()
	catalog := []string{"main-chat", "manually-assigned", "generic-embed-8b", p.Slots[capabilities.Vision].ModelID, p.Slots[capabilities.Translation].ModelID}
	a.cacheProviderModels(conn.ID, catalog)
	cfg := a.currentConfig()
	reopened, err := New(&cfg, filepath.Join(cfg.Storage.DataDir, "akes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
	if hits.Load() != 0 {
		t.Fatal("reopening the application probed the provider")
	}
	sess, err := a.Web.Sessions().Create(ctx, domain.UserIDFromContext(ctx), "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	conv, err := a.Conversation.CreateConversation(ctx, "", "Catalog", "en")
	if err != nil {
		t.Fatal(err)
	}
	handler := a.Web.Handler()
	get := func(path string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: "akes_session", Value: sess.Token})
		req.AddCookie(&http.Cookie{Name: "akes_lang", Value: "en"})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Body.String()
	}
	settings := get("/settings")
	for _, label := range []string{"Active by default", "Endpoint check required", "Slot disabled", "Connection unavailable"} {
		if !strings.Contains(settings, label) {
			t.Fatalf("settings missing status %q", label)
		}
	}
	get("/onboarding?step=3")
	chat := get("/?conv=" + conv.ID)
	for _, model := range catalog[1:] {
		if strings.Contains(chat, model) {
			t.Fatalf("specialized model in chat list: %s", model)
		}
	}
	path := "/api/providers/" + conn.ID + "/models?chat=1"
	var cached, refreshed struct{ Models []string }
	if err := json.Unmarshal([]byte(get(path+"&cached=1")), &cached); err != nil || len(cached.Models) != 1 || cached.Models[0] != "main-chat" || hits.Load() != 0 {
		t.Fatalf("automatic model options called provider or leaked specializations: %+v count=%d err=%v", cached, hits.Load(), err)
	}
	if err := json.Unmarshal([]byte(get(path)), &refreshed); err != nil || len(refreshed.Models) != 1 || refreshed.Models[0] != "main-chat" || hits.Load() != 1 {
		t.Fatalf("filtered explicit refresh: %+v count=%d err=%v", refreshed, hits.Load(), err)
	}
	if err := capabilities.Change(ctx, a.Store.DB(), func(s *capabilities.Settings) { s.LocalOnly = true }); err != nil {
		t.Fatal(err)
	}
	if got := get("/?conv=" + conv.ID); !strings.Contains(got, `data-tool-toggle="web" disabled aria-pressed="false"`) || hits.Load() != 1 {
		t.Fatal("chat displayed Web Search as active in local-only mode")
	}

}
