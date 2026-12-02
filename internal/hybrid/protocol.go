package hybrid

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/AVP-Dev/akes/internal/security"
)

var (
	ErrBridgeNotFound     = errors.New("client bridge not found")
	ErrBridgeOffline      = errors.New("client bridge is not connected")
	ErrBridgeRevoked      = errors.New("client bridge has been revoked")
	ErrBridgeUnauthorized = errors.New("client bridge authentication failed")
	ErrCapabilityDisabled = errors.New("requested client capability is disabled")
	ErrPathDenied         = errors.New("client path denied by local confinement policy")
	ErrCommandDenied      = errors.New("client command denied by local security policy")
	ErrApprovalRequired   = errors.New("local user confirmation required (fail closed)")
	ErrApprovalDenied     = errors.New("operation denied by local confirmation gate")
)

const (
	MaxPayloadBytes     = 4 * 1024 * 1024 // 4 MiB
	MaxReadBytes        = 512 * 1024      // 512 KiB max file read per tool call
	MaxWriteBytes       = 512 * 1024      // 512 KiB max file write per tool call
	DefaultCmdTimeout   = 30              // seconds
	MaxCmdTimeout       = 120             // seconds
	MaxListEntries      = 500
	TokenPrefix         = "akes_br_"
	DefaultProtocolPing = 25
)

// CapabilitySet defines per-profile client capabilities. All fields default to false (zero-trust).
type CapabilitySet struct {
	FSRead  bool `json:"fs_read"`
	FSWrite bool `json:"fs_write"`
	CLIExec bool `json:"cli_exec"`
}

// Intersect returns the logical AND of two CapabilitySets so neither server nor client
// can escalate capabilities beyond what both explicitly permit.
func (c CapabilitySet) Intersect(other CapabilitySet) CapabilitySet {
	return CapabilitySet{
		FSRead:  c.FSRead && other.FSRead,
		FSWrite: c.FSWrite && other.FSWrite,
		CLIExec: c.CLIExec && other.CLIExec,
	}
}

// BridgeEnvelope wraps every WebSocket JSON frame between AKES Server and Client Bridge.
type BridgeEnvelope struct {
	Type      string          `json:"type"` // "hello", "cap_request", "cap_response", "ping", "pong", "revoke"
	RequestID string          `json:"request_id,omitempty"`
	Error     string          `json:"error,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// ClientHello is sent by the client immediately after WebSocket authentication succeeds.
type ClientHello struct {
	ClientName      string        `json:"client_name"`
	OS              string        `json:"os"`
	Arch            string        `json:"arch"`
	Capabilities    CapabilitySet `json:"capabilities"`
	Roots           []string      `json:"roots,omitempty"`
	AllowedCommands []string      `json:"allowed_commands,omitempty"`
}

// CapabilityRequest represents an explicit, structured capability invocation sent from Server to Client.
type CapabilityRequest struct {
	Operation  string   `json:"operation"` // "fs.list", "fs.read", "fs.write", "cli.exec"
	RootAlias  string   `json:"root_alias,omitempty"`
	RelPath    string   `json:"rel_path,omitempty"`
	Content    string   `json:"content,omitempty"`
	Command    string   `json:"command,omitempty"`
	Args       []string `json:"args,omitempty"`
	CwdAlias   string   `json:"cwd_alias,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	TimeoutSec int      `json:"timeout_sec,omitempty"`
}

// CapabilityResponse returns the bounded outcome of a client capability execution.
type CapabilityResponse struct {
	OK               bool   `json:"ok"`
	Output           any    `json:"output,omitempty"`
	Error            string `json:"error,omitempty"`
	RequiresApproval bool   `json:"requires_approval,omitempty"`
	DeniedReason     string `json:"denied_reason,omitempty"`
}

// IsLocalSensitivePath performs strict defense-in-depth sensitive path detection across all path segments,
// blocking SSH/GPG/cloud credentials, AKES vault/config/DB files, and OS credential stores even inside a root.
func IsLocalSensitivePath(fullPath, relPath string) bool {
	if security.IsSensitivePath(fullPath) {
		return true
	}
	checkSegments := func(p string) bool {
		slash := strings.ToLower(filepath.ToSlash(p))
		slash = strings.NewReplacer("=", "/", ":", "/", "@", "/").Replace(slash)
		for _, seg := range strings.Split(slash, "/") {
			seg = strings.TrimSpace(seg)
			if seg == "" || seg == "." {
				continue
			}
			switch seg {
			case ".ssh", ".gnupg", ".aws", ".kube", ".docker", ".npmrc", ".netrc",
				".akes.master.key", "akes.db", "akes.db-wal", "akes.db-shm",
				"akes.yaml", "akes.runtime.yaml", ".env", "keychains",
				"credentials", "secrets":
				return true
			}
			if strings.HasPrefix(seg, ".akes.") || strings.HasPrefix(seg, ".env.") || strings.HasSuffix(seg, ".dpapi") || strings.HasSuffix(seg, ".pem") || strings.HasSuffix(seg, ".key") {
				return true
			}
		}
		return false
	}
	return checkSegments(relPath) || checkSegments(fullPath)
}
