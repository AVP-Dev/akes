//go:build linux

package security

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type linuxKeyring struct{}

// NewOSKeyring returns the platform-native credential store for Linux Secret Service (libsecret / secret-tool).
func NewOSKeyring(stateDir string) KeyringStore {
	return &linuxKeyring{}
}

func (k *linuxKeyring) Name() string { return "linux-secret-service" }

func (k *linuxKeyring) Available() bool {
	if strings.TrimSpace(os.Getenv("AKES_DISABLE_KEYRING")) == "1" {
		return false
	}
	if strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) == "" {
		return false
	}
	if _, err := exec.LookPath("secret-tool"); err != nil {
		return false
	}
	return true
}

func (k *linuxKeyring) Get(service, account string) (string, error) {
	if !k.Available() {
		return "", ErrKeyringUnavailable
	}
	cmd := exec.Command("secret-tool", "lookup", "service", service, "account", account)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		val := strings.TrimSpace(stdout.String())
		if val == "" {
			return "", ErrKeyringNotFound
		}
		return val, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.TrimSpace(stderr.String()) == "" {
		return "", ErrKeyringNotFound
	}
	return "", fmt.Errorf("%w: %s (%v)", ErrKeyringUnavailable, strings.TrimSpace(stderr.String()), err)
}

func (k *linuxKeyring) Set(service, account, secret string) error {
	if !k.Available() {
		return ErrKeyringUnavailable
	}
	cmd := exec.Command("secret-tool", "store", "--label", "AKES Vault Master Key", "service", service, "account", account)
	cmd.Stdin = strings.NewReader(secret)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s (%v)", ErrKeyringUnavailable, strings.TrimSpace(stderr.String()), err)
	}
	return nil
}

func (k *linuxKeyring) Delete(service, account string) error {
	if !k.Available() {
		return ErrKeyringUnavailable
	}
	cmd := exec.Command("secret-tool", "clear", "service", service, "account", account)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s (%v)", ErrKeyringUnavailable, strings.TrimSpace(stderr.String()), err)
	}
	return nil
}
