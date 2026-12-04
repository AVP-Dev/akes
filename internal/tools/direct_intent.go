package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/AVP-Dev/akes/internal/domain"
)

// DirectIntentBinding captures trusted request provenance and an adapter-validated typed scope.
// It is not an authorization decision: action-family adapters must first prove the request maps
// to the exact operation/resources, and Go policy must still grant/execute that scope.
type DirectIntentBinding struct {
	AuthorizationSource string
	UserID              string
	ConversationID      string
	ExecutionScopeID    string
	TaskID              string
	Operation           string
	Resources           []string
	RequestSHA256       string
}

// BindDirectIntent binds a typed proposal to the authenticated current user turn for auditing.
// Calling this helper alone never grants permissions or executes an action.
func BindDirectIntent(ctx context.Context, operation string, resources []string) (DirectIntentBinding, error) {
	userID := domain.UserIDFromContext(ctx)
	request := strings.TrimSpace(TurnRequest(ctx))
	operation = strings.TrimSpace(operation)
	if userID == "" || request == "" || !DirectUserIntentAllowed(ctx) || operation == "" || len(resources) == 0 {
		return DirectIntentBinding{}, errors.New("direct intent requires authenticated user, attended current user turn, typed operation, and bounded resources")
	}
	boundResources := make([]string, 0, len(resources))
	for _, resource := range resources {
		resource = strings.TrimSpace(resource)
		if resource == "" {
			return DirectIntentBinding{}, errors.New("direct intent resource scope contains an empty value")
		}
		boundResources = append(boundResources, resource)
	}
	sum := sha256.Sum256([]byte(request))
	return DirectIntentBinding{
		AuthorizationSource: "direct_user_request",
		UserID:              userID,
		ConversationID:      domain.ConversationID(ctx),
		ExecutionScopeID:    domain.ExecutionScopeID(ctx),
		TaskID:              domain.TaskID(ctx),
		Operation:           operation,
		Resources:           boundResources,
		RequestSHA256:       hex.EncodeToString(sum[:]),
	}, nil
}

// AuditMarker is safe to persist: it identifies the authorization source and request hash
// without copying possibly sensitive user prompt text into tool/action records.
func (b DirectIntentBinding) AuditMarker() string {
	return fmt.Sprintf("authorization_source=%s operation=%s request_sha256=%s", b.AuthorizationSource, b.Operation, b.RequestSHA256)
}
