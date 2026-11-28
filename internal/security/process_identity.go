package security

// OS process identity verification to prevent PID-reuse termination hazards after restart.
// Adapted from AVP-Dev/talos (commit e08b8192ce094a39531daa2447014c2609af459d, src/process_identity.rs).

import (
	"errors"
	"strings"
)

var ErrProcessIdentityUnavailable = errors.New("OS process identity source is unavailable")

// ProcessIdentityCheck classifies whether a live PID matches a previously recorded process fingerprint.
type ProcessIdentityCheck string

const (
	IdentityNotRecorded      ProcessIdentityCheck = "not_recorded"
	IdentityMatches          ProcessIdentityCheck = "matches"
	IdentityDifferentProcess ProcessIdentityCheck = "different_process"
	IdentityUnavailable      ProcessIdentityCheck = "unavailable"
)

// CaptureProcessIdentity captures an OS-level process fingerprint binding boot session,
// PID, process group ID, and process start timestamp.
func CaptureProcessIdentity(pid int) (string, error) {
	if pid <= 0 {
		return "", errors.New("pid must be greater than zero")
	}
	return capturePlatformProcessIdentity(pid)
}

// VerifyProcessIdentity compares live OS process metadata for pid against recordedFingerprint.
func VerifyProcessIdentity(pid int, recordedFingerprint string) ProcessIdentityCheck {
	recorded := strings.TrimSpace(recordedFingerprint)
	if pid <= 0 || recorded == "" {
		return IdentityNotRecorded
	}
	live, err := CaptureProcessIdentity(pid)
	if err != nil {
		if errors.Is(err, ErrProcessIdentityUnavailable) {
			return IdentityUnavailable
		}
		return IdentityDifferentProcess
	}
	if live == recorded {
		return IdentityMatches
	}
	return IdentityDifferentProcess
}
