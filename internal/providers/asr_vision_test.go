package providers

import (
	"context"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
)

func TestIndependentASRAndVisionProfiles(t *testing.T) {
	ps, _, u1, _ := setupProvidersTest(t)
	ctx := domain.WithUser(context.Background(), u1)

	asrConn, err := ps.CreateConnection(ctx, CreateConnectionInput{
		Name:           "Groq Whisper",
		Kind:           "cloud_api",
		ProviderPreset: "custom",
		BaseURL:        "https://api.groq.com/openai/v1",
		ModelID:        "whisper-large-v3",
		RawAPIKey:      "gsk_asr_secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	visConn, err := ps.CreateConnection(ctx, CreateConnectionInput{
		Name:           "OpenAI Vision",
		Kind:           "cloud_api",
		ProviderPreset: "openai",
		BaseURL:        "https://api.openai.com/v1",
		ModelID:        "gpt-4o",
		RawAPIKey:      "sk_vision_secret",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := ps.SetRoleProfile(ctx, "user", "", "asr", asrConn.ID, asrConn.ModelID, ""); err != nil {
		t.Fatal(err)
	}
	if err := ps.SetRoleProfile(ctx, "user", "", "vision", visConn.ID, visConn.ModelID, ""); err != nil {
		t.Fatal(err)
	}

	// Disabling ASR connection must NOT affect Vision profile!
	if err := ps.SetEnabled(ctx, asrConn.ID, false); err != nil {
		t.Fatal(err)
	}
	rpVis, ok, err := ps.ResolveEffectiveRole(ctx, "vision", "", "", "")
	if err != nil || !ok || rpVis.ConnectionID != visConn.ID {
		t.Fatalf("expected vision profile intact, got %+v ok=%v err=%v", rpVis, ok, err)
	}
	gotVis, err := ps.GetConnection(ctx, rpVis.ConnectionID)
	if err != nil || !gotVis.Enabled {
		t.Fatalf("expected vision connection enabled, got %+v err=%v", gotVis, err)
	}
}
