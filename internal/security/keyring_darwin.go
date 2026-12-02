//go:build darwin

package security

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type darwinKeyring struct{}

// NewOSKeyring returns the platform-native credential store for macOS Keychain.
func NewOSKeyring(stateDir string) KeyringStore {
	return &darwinKeyring{}
}

func (k *darwinKeyring) Name() string { return "macos-keychain" }

func (k *darwinKeyring) Available() bool {
	if strings.TrimSpace(os.Getenv("AKES_DISABLE_KEYRING")) == "1" {
		return false
	}
	if _, err := exec.LookPath("security"); err != nil {
		return false
	}
	return true
}

func (k *darwinKeyring) Get(service, account string) (string, error) {
	if !k.Available() {
		return "", ErrKeyringUnavailable
	}
	cmd := exec.Command("security", "find-generic-password", "-s", service, "-a", account, "-w")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return strings.TrimSpace(stdout.String()), nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 44 {
		return "", ErrKeyringNotFound
	}
	errMsg := strings.ToLower(stderr.String())
	if strings.Contains(errMsg, "could not be found") {
		return "", ErrKeyringNotFound
	}
	return "", fmt.Errorf("%w: %s (%v)", ErrKeyringUnavailable, strings.TrimSpace(stderr.String()), err)
}

func (k *darwinKeyring) Set(service, account, secret string) error {
	if !k.Available() {
		return ErrKeyringUnavailable
	}
	// Pass the secret on the login keychain; -U updates existing entries idempotently.
	cmd := exec.Command("security", "add-generic-password", "-U", "-s", service, "-a", account, "-w", secret)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s (%v)", ErrKeyringUnavailable, strings.TrimSpace(stderr.String()), err)
	}
	return nil
}

func (k *darwinKeyring) Delete(service, account string) error {
	if !k.Available() {
		return ErrKeyringUnavailable
	}
	cmd := exec.Command("security", "delete-generic-password", "-s", service, "-a", account)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 44 {
		return ErrKeyringNotFound
	}
	return fmt.Errorf("%w: %s (%v)", ErrKeyringUnavailable, strings.TrimSpace(stderr.String()), err)
}
