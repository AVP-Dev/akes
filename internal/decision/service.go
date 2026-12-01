package decision

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
)

type Operation string

const (
	Classify Operation = "classify"
	Choose   Operation = "choose"
	Evaluate Operation = "evaluate"
	Verify   Operation = "verify"
)

type Capability string

const (
	ChoiceCapability Capability = "choice"
	ScoreCapability  Capability = "score"
	NoulCapability   Capability = "noul"
)

type Candidate struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

type Request struct {
	Profile        string
	ProfileVersion int
	Operation      Operation
	Question       string
	State          string
	Candidates     []Candidate
	Threshold      float64
	Caller         string
	LocalOnly      bool
}

type Decision struct {
	ID             string             `json:"id"`
	Profile        string             `json:"profile"`
	ProfileVersion int                `json:"profile_version"`
	Operation      Operation          `json:"operation"`
	Choice         string             `json:"choice,omitempty"`
	Scores         map[string]float64 `json:"scores,omitempty"`
	Confidence     float64            `json:"confidence"`
	ModelID        string             `json:"model_id,omitempty"`
	ModelVersion   string             `json:"model_version,omitempty"`
	Duration       time.Duration      `json:"duration"`
	Status         string             `json:"status"`
	Uncertain      bool               `json:"uncertain"`
	Truncated      bool               `json:"truncated,omitempty"`
	Fallback       string             `json:"fallback,omitempty"`
	Error          string             `json:"error,omitempty"`
}

type Provider interface {
	Capabilities() map[Capability]bool
	Decide(context.Context, []Request) ([]Decision, error)
}

type ModelProvider interface {
	Provider
	io.Closer
}

type Service struct {
	mu       sync.RWMutex
	provider Provider
	enabled  bool
}

func NewService(provider Provider, enabled bool) *Service {
	return &Service{provider: provider, enabled: enabled && provider != nil}
}

func (s *Service) Enabled() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.enabled
}

// IsWarm reports whether the active provider is already loaded and ready for low-latency inference.
func (s *Service) IsWarm() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	prov := s.provider
	enabled := s.enabled
	s.mu.RUnlock()
	if !enabled || prov == nil {
		return false
	}
	if w, ok := prov.(interface{ IsWarm() bool }); ok {
		return w.IsWarm()
	}
	return true
}

// ReplaceProvider serializes activation with in-flight inference so old runtimes can be closed safely.
func (s *Service) ReplaceProvider(provider Provider, enabled bool) Provider {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.provider
	s.provider = provider
	s.enabled = enabled && provider != nil
	return old
}

// Decide returns explicit uncertain results when the optional service is unavailable.
// Callers must treat these as hints; this service never authorizes an action.
func (s *Service) Decide(ctx context.Context, reqs []Request) ([]Decision, error) {
	if len(reqs) == 0 {
		return nil, nil
	}
	results := make([]Decision, len(reqs))
	if s == nil {
		for i, req := range reqs {
			results[i] = uncertainResult(req, "decision service disabled")
		}
		return results, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.enabled || s.provider == nil {
		for i, req := range reqs {
			results[i] = uncertainResult(req, "decision service disabled")
		}
		return results, nil
	}
	capabilities := s.provider.Capabilities()
	for _, req := range reqs {
		if err := validateRequest(req); err != nil {
			return nil, err
		}
		if !capabilities[capabilityFor(req.Operation)] {
			return nil, fmt.Errorf("provider does not support %s", req.Operation)
		}
	}
	start := time.Now()
	decisions, err := s.provider.Decide(ctx, reqs)
	if err != nil {
		for i, req := range reqs {
			results[i] = uncertainResult(req, "provider unavailable")
			results[i].Duration = time.Since(start)
			results[i].Error = err.Error()
		}
		return results, nil
	}
	if len(decisions) != len(reqs) {
		return nil, errors.New("decision provider returned an unexpected result count")
	}
	for i := range decisions {
		decisions[i].Profile = reqs[i].Profile
		decisions[i].ProfileVersion = reqs[i].ProfileVersion
		decisions[i].Operation = reqs[i].Operation
		if reqs[i].Threshold > 0 && decisions[i].Confidence < reqs[i].Threshold {
			decisions[i].Uncertain = true
			decisions[i].Status = "uncertain"
		}
		if decisions[i].Truncated {
			decisions[i].Uncertain = true
			decisions[i].Status = "uncertain"
		}
	}
	return decisions, nil
}

const juliaMaxOptions = 20

func validateRequest(req Request) error {
	if strings.TrimSpace(req.Profile) == "" || req.ProfileVersion < 1 {
		return errors.New("decision profile and positive profile version are required")
	}
	if strings.TrimSpace(req.Question) == "" || strings.TrimSpace(req.State) == "" {
		return errors.New("decision question and state are required")
	}
	if len(req.Candidates) < 2 || len(req.Candidates) > juliaMaxOptions {
		return errors.New("decision requires 2 to 20 candidates")
	}
	seen := make(map[string]bool, len(req.Candidates))
	for _, candidate := range req.Candidates {
		if strings.TrimSpace(candidate.ID) == "" || strings.TrimSpace(candidate.Description) == "" || seen[candidate.ID] {
			return errors.New("decision candidate IDs and descriptions must be nonempty and IDs unique")
		}
		seen[candidate.ID] = true
	}
	if req.Threshold < 0 || req.Threshold > 1 {
		return errors.New("decision threshold must be between 0 and 1")
	}
	switch req.Operation {
	case Classify, Choose, Evaluate, Verify:
		return nil
	default:
		return fmt.Errorf("unsupported decision operation %q", req.Operation)
	}
}

func capabilityFor(op Operation) Capability {
	switch op {
	case Evaluate:
		return ScoreCapability
	case Verify:
		return NoulCapability
	default:
		return ChoiceCapability
	}
}

func uncertainResult(req Request, reason string) Decision {
	return Decision{
		ID:             newDecisionID(),
		Profile:        req.Profile,
		ProfileVersion: req.ProfileVersion,
		Operation:      req.Operation,
		Status:         "unavailable",
		Uncertain:      true,
		Fallback:       reason,
	}
}

func newDecisionID() string { return domain.NewID("dec") }
