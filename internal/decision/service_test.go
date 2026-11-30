package decision

import (
	"context"
	"errors"
	"testing"
)

type fakeProvider struct {
	decisions []Decision
	err       error
	called    bool
}

func (f *fakeProvider) Capabilities() map[Capability]bool {
	return map[Capability]bool{ChoiceCapability: true, ScoreCapability: true, NoulCapability: true}
}

func (f *fakeProvider) Decide(context.Context, []Request) ([]Decision, error) {
	f.called = true
	return f.decisions, f.err
}

func TestDisabledServiceReturnsUncertainFallback(t *testing.T) {
	req, err := RequestForProfile("web_search_required", "Is this current?", "conversation")
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewService(nil, false).Decide(context.Background(), []Request{req})
	if err != nil || len(got) != 1 {
		t.Fatalf("Decide() = %v, %v", got, err)
	}
	if !got[0].Uncertain || got[0].Status != "unavailable" || got[0].Fallback != "decision service disabled" {
		t.Fatalf("unexpected fallback: %+v", got[0])
	}
}

func TestThresholdAndTruncationForceUncertain(t *testing.T) {
	req := Request{Profile: "p", ProfileVersion: 1, Operation: Choose, Question: "q", State: "s", Threshold: .8,
		Candidates: []Candidate{{ID: "a", Description: "A"}, {ID: "b", Description: "B"}}}
	p := &fakeProvider{decisions: []Decision{{Choice: "a", Confidence: .79, Status: "ok"}}}
	got, err := NewService(p, true).Decide(context.Background(), []Request{req})
	if err != nil || !got[0].Uncertain || got[0].Status != "uncertain" {
		t.Fatalf("low confidence should be uncertain: %+v, %v", got, err)
	}
	p.decisions = []Decision{{Choice: "a", Confidence: .99, Status: "ok", Truncated: true}}
	got, err = NewService(p, true).Decide(context.Background(), []Request{req})
	if err != nil || !got[0].Uncertain || got[0].Status != "uncertain" {
		t.Fatalf("truncated input should be uncertain: %+v, %v", got, err)
	}
}

func TestProviderFailureFallsBackWithoutBlockingCaller(t *testing.T) {
	req, err := RequestForProfile("tool_required", "question", "conversation")
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProvider{err: errors.New("runtime stopped")}
	got, err := NewService(p, true).Decide(context.Background(), []Request{req})
	if err != nil || !p.called || !got[0].Uncertain || got[0].Status != "unavailable" || got[0].Fallback != "provider unavailable" {
		t.Fatalf("unexpected provider fallback: %+v, %v", got, err)
	}
}

func TestProfileCatalogHasVersionedRequests(t *testing.T) {
	for name, profile := range Profiles {
		if profile.Version < 1 || len(profile.Candidates) < 2 || profile.Threshold <= 0 || profile.Threshold > 1 {
			t.Errorf("invalid profile %q: %+v", name, profile)
		}
		req, err := RequestForProfile(name, "test state", "test")
		if err != nil || req.Profile != name || req.ProfileVersion != profile.Version {
			t.Errorf("profile request %q = %+v, %v", name, req, err)
		}
	}
}

func TestValidateRejectsDuplicateCandidateIDs(t *testing.T) {
	err := validateRequest(Request{Profile: "p", ProfileVersion: 1, Operation: Choose, Question: "q", State: "s", Candidates: []Candidate{
		{ID: "same", Description: "first"}, {ID: "same", Description: "second"},
	}})
	if err == nil {
		t.Fatal("expected duplicate candidate IDs to be rejected")
	}
}
