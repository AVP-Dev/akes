package hosttools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

func TestHostVolumesIsReadOnlyAuthenticatedAndBounded(t *testing.T) {
	reg := tools.NewRegistry(4096, nil, security.NewRedactor(), nil)
	if err := RegisterVolumes(reg); err != nil {
		t.Fatal(err)
	}
	if defs := reg.DefinitionsForAccess(domain.AccessRead); len(defs) != 1 || defs[0].Function.Name != "host.volumes" {
		t.Fatalf("host volume discovery should be a read-only tool: %+v", defs)
	}
	unauthenticated := reg.Execute(context.Background(), "host.volumes", `{}`)
	if unauthenticated.OK {
		t.Fatal("unauthenticated volume discovery succeeded")
	}
	ctx := domain.WithUser(context.Background(), &domain.User{ID: "volume-user", Role: domain.RoleAdmin})
	result := reg.Execute(ctx, "host.volumes", `{}`)
	if !result.OK {
		t.Fatalf("authenticated volume discovery failed: %s", result.Error)
	}
	var output struct {
		Volumes   []string `json:"volumes"`
		Supported bool     `json:"supported"`
		Scope     string   `json:"scope"`
	}
	if err := json.Unmarshal([]byte(result.Output), &output); err != nil {
		t.Fatal(err)
	}
	if output.Scope != "AKES server host only" {
		t.Fatalf("volume scope was not explicit: %+v", output)
	}
	for _, volume := range output.Volumes {
		if volume == "" {
			t.Fatal("volume result contains an empty root")
		}
	}
}
