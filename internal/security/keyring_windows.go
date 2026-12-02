//go:build windows

package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const cryptprotectUIForbidden = 0x1

var (
	modCrypt32             = windows.NewLazySystemDLL("crypt32.dll")
	procCryptProtectData   = modCrypt32.NewProc("CryptProtectData")
	procCryptUnprotectData = modCrypt32.NewProc("CryptUnprotectData")
)

type dataBlob struct {
	cbData uint32
	pbData *byte
}

type windowsDPAPIKeyring struct {
	stateDir string
}

// NewOSKeyring returns a DPAPI-backed credential store on Windows bound to the current OS user.
func NewOSKeyring(stateDir string) KeyringStore {
	return &windowsDPAPIKeyring{stateDir: stateDir}
}

func (k *windowsDPAPIKeyring) Name() string { return "windows-dpapi" }

func (k *windowsDPAPIKeyring) Available() bool {
	if strings.TrimSpace(os.Getenv("AKES_DISABLE_KEYRING")) == "1" || strings.TrimSpace(k.stateDir) == "" {
		return false
	}
	return procCryptProtectData.Find() == nil && procCryptUnprotectData.Find() == nil
}

func (k *windowsDPAPIKeyring) blobPath(service, account string) string {
	safeSvc := strings.NewReplacer("/", "_", "\\", "_", ":", "_").Replace(service)
	safeAcct := strings.NewReplacer("/", "_", "\\", "_", ":", "_").Replace(account)
	return filepath.Join(k.stateDir, fmt.Sprintf(".%s.%s.dpapi", safeSvc, safeAcct))
}

func (k *windowsDPAPIKeyring) Get(service, account string) (string, error) {
	if !k.Available() {
		return "", ErrKeyringUnavailable
	}
	cipherBytes, err := os.ReadFile(k.blobPath(service, account))
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrKeyringNotFound
	}
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrKeyringUnavailable, err)
	}
	if len(cipherBytes) == 0 {
		return "", ErrKeyringNotFound
	}
	inBlob := dataBlob{
		cbData: uint32(len(cipherBytes)),
		pbData: &cipherBytes[0],
	}
	entropy := []byte(service + ":" + account)
	var entropyBlob dataBlob
	if len(entropy) > 0 {
		entropyBlob = dataBlob{cbData: uint32(len(entropy)), pbData: &entropy[0]}
	}
	var outBlob dataBlob
	r1, _, callErr := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0,
		uintptr(unsafe.Pointer(&entropyBlob)),
		0,
		0,
		cryptprotectUIForbidden,
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r1 == 0 {
		return "", fmt.Errorf("%w: CryptUnprotectData: %v", ErrKeyringUnavailable, callErr)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.pbData)))
	plain := unsafe.Slice(outBlob.pbData, outBlob.cbData)
	out := make([]byte, len(plain))
	copy(out, plain)
	return strings.TrimSpace(string(out)), nil
}

func (k *windowsDPAPIKeyring) Set(service, account, secret string) error {
	if !k.Available() {
		return ErrKeyringUnavailable
	}
	raw := []byte(secret)
	if len(raw) == 0 {
		return errors.New("empty keyring secret")
	}
	if err := os.MkdirAll(k.stateDir, 0o700); err != nil {
		return fmt.Errorf("%w: %v", ErrKeyringUnavailable, err)
	}
	inBlob := dataBlob{
		cbData: uint32(len(raw)),
		pbData: &raw[0],
	}
	entropy := []byte(service + ":" + account)
	entropyBlob := dataBlob{cbData: uint32(len(entropy)), pbData: &entropy[0]}
	desc, _ := windows.UTF16PtrFromString("AKES Vault Master Key")
	var outBlob dataBlob
	r1, _, callErr := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		uintptr(unsafe.Pointer(desc)),
		uintptr(unsafe.Pointer(&entropyBlob)),
		0,
		0,
		cryptprotectUIForbidden,
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r1 == 0 {
		return fmt.Errorf("%w: CryptProtectData: %v", ErrKeyringUnavailable, callErr)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.pbData)))
	cipherSlice := unsafe.Slice(outBlob.pbData, outBlob.cbData)
	dest := k.blobPath(service, account)
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, cipherSlice, 0o600); err != nil {
		return fmt.Errorf("%w: %v", ErrKeyringUnavailable, err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("%w: %v", ErrKeyringUnavailable, err)
	}
	return nil
}

func (k *windowsDPAPIKeyring) Delete(service, account string) error {
	if !k.Available() {
		return ErrKeyringUnavailable
	}
	err := os.Remove(k.blobPath(service, account))
	if errors.Is(err, os.ErrNotExist) {
		return ErrKeyringNotFound
	}
	return err
}
