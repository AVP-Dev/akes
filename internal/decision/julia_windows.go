//go:build windows

package decision

import (
	"context"
	"errors"
)

type JuliaConfig struct {
	RuntimePath       string
	ModelPath         string
	TokenizerPath     string
	RuntimeAPIVersion uint32
	CPUThreads        int
	ModelID           string
	ModelVersion      string
}

// JuliaAdapter is a Windows build stub for the deprecated Julia 1.5 ONNX adapter (ADR-018).
// Windows local decision inference uses Julia2Adapter or CloudflareProvider.
type JuliaAdapter struct{}

func NewJuliaAdapter(_ JuliaConfig) (*JuliaAdapter, error) {
	return nil, errors.New("Julia 1.5 ONNX runtime is not supported on Windows; use Julia 2 or Cloudflare Decision Service")
}

func (a *JuliaAdapter) Capabilities() map[Capability]bool {
	return map[Capability]bool{}
}

func (a *JuliaAdapter) Decide(_ context.Context, _ []Request) ([]Decision, error) {
	return nil, errors.New("Julia 1.5 ONNX runtime is not supported on Windows")
}

func (a *JuliaAdapter) Close() error { return nil }
