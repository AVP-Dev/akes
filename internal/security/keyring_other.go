//go:build !darwin && !linux && !windows

package security

type noopKeyring struct{}

// NewOSKeyring returns an unavailable keyring store on unsupported targets.
func NewOSKeyring(stateDir string) KeyringStore {
	return &noopKeyring{}
}

func (k *noopKeyring) Name() string                                { return "unsupported" }
func (k *noopKeyring) Available() bool                             { return false }
func (k *noopKeyring) Get(service, account string) (string, error) { return "", ErrKeyringUnavailable }
func (k *noopKeyring) Set(service, account, secret string) error   { return ErrKeyringUnavailable }
func (k *noopKeyring) Delete(service, account string) error        { return ErrKeyringUnavailable }
