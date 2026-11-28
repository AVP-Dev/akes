//go:build !linux && !darwin

package security

func capturePlatformProcessIdentity(_ int) (string, error) {
	return "", ErrProcessIdentityUnavailable
}
