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
	for _, field := range []string{service, account, secret} {
		if strings.ContainsAny(field, "\r\n\"\\") {
			return fmt.Errorf("%w: unsupported characters for macOS Keychain interactive input", ErrKeyringUnavailable)
		}
	}
	// Use `security -i` over stdin so the secret never appears in process argv (`ps`).
	cmd := exec.Command("security", "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s \"%s\" -a \"%s\" -w \"%s\"\n", service, account, secret))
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
