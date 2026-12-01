//go:build !linux && !darwin && !windows

package security

func capturePlatformProcessIdentity(_ int) (string, error) {
	return "", ErrProcessIdentityUnavailable
}
