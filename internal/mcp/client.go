package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AVP-Dev/akes/internal/buildinfo"
	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

// ServerConfig configures an HTTP or stdio JSON-RPC MCP server.
type ServerConfig struct {
	Name              string
	URL               string
	Command           string
	Args              []string
	Env               map[string]string
	Headers           map[string]string
	ReadOnlyTools     map[string]bool
	AllowLocalNetwork bool
	Timeout           time.Duration
}

// RemoteTool describes a tool advertised by an MCP server.
type RemoteTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Client is a pure-Go JSON-RPC 2.0 MCP client over SSRF-safe HTTP or local stdio.
type Client struct {
	cfg        ServerConfig
	httpClient *http.Client
	reqSeq     atomic.Int64

	stdioMu     sync.Mutex
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	lines       chan stdioLine
	scanStop    chan struct{}
	initialized bool
}

type stdioLine struct {
	data []byte
	err  error
}

// NewClient constructs an SSRF-safe MCP HTTP or local stdio client.
func NewClient(cfg ServerConfig) (*Client, error) {
	if strings.TrimSpace(cfg.Name) == "" {
		return nil, errors.New("mcp server name is required")
	}
	hasURL := strings.TrimSpace(cfg.URL) != ""
	hasCmd := strings.TrimSpace(cfg.Command) != ""
	if !hasURL && !hasCmd {
		return nil, errors.New("mcp server url or command is required")
	}
	if hasURL && hasCmd {
		return nil, errors.New("mcp server url and command are mutually exclusive")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	cfg.Timeout = timeout
	if hasCmd {
		if err := security.InspectExecCommand(cfg.Command, cfg.Args); err != nil {
			return nil, fmt.Errorf("mcp %s unsafe command: %w", cfg.Name, err)
		}
		return &Client{cfg: cfg}, nil
	}
	hc := security.NewSafeHTTPClient(security.OutboundPolicy{
		AllowPrivateNetwork: cfg.AllowLocalNetwork,
		AllowPlainHTTP:      cfg.AllowLocalNetwork,
		Timeout:             timeout,
	})
	return &Client{cfg: cfg, httpClient: hc}, nil
}

// Close terminates any active stdio MCP subprocess.
func (c *Client) Close() error {
	c.stdioMu.Lock()
	defer c.stdioMu.Unlock()
	return c.closeStdioLocked()
}

func (c *Client) closeStdioLocked() error {
	c.initialized = false
	if c.scanStop != nil {
		close(c.scanStop)
		c.scanStop = nil
	}
	if c.stdin != nil {
		_ = c.stdin.Close()
		c.stdin = nil
	}
	if c.cmd != nil {
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		_ = c.cmd.Wait()
		c.cmd = nil
	}
	c.lines = nil
	return nil
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if strings.TrimSpace(c.cfg.Command) != "" {
		return c.callStdio(ctx, method, params)
	}
	return c.callHTTP(ctx, method, params)
}

func (c *Client) callHTTP(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.reqSeq.Add(1)
	body, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range c.cfg.Headers {
		req.Header.Set(k, v)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mcp %s HTTP %d: %s", c.cfg.Name, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out rpcResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("mcp %s invalid JSON-RPC response: %w", c.cfg.Name, err)
	}
	if out.Error != nil {
		return nil, fmt.Errorf("mcp %s error %d: %s", c.cfg.Name, out.Error.Code, out.Error.Message)
	}
	return out.Result, nil
}

func (c *Client) callStdio(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.stdioMu.Lock()
	defer c.stdioMu.Unlock()

	if err := c.ensureStdioLocked(ctx); err != nil {
		return nil, err
	}
	res, err := c.roundTripStdioLocked(ctx, method, params)
	if err != nil {
		_ = c.closeStdioLocked()
		return nil, err
	}
	return res, nil
}

func (c *Client) ensureStdioLocked(ctx context.Context) error {
	if c.cmd != nil && c.stdin != nil && c.lines != nil && c.initialized {
		return nil
	}
	_ = c.closeStdioLocked()

	cmd := exec.Command(c.cfg.Command, c.cfg.Args...)
	cmd.WaitDelay = 3 * time.Second
	if len(c.cfg.Env) > 0 {
		env := os.Environ()
		for k, v := range c.cfg.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("mcp %s stdin pipe: %w", c.cfg.Name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("mcp %s stdout pipe: %w", c.cfg.Name, err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("mcp %s start %q: %w", c.cfg.Name, c.cfg.Command, err)
	}
	lines := make(chan stdioLine, 32)
	scanStop := make(chan struct{})
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			cp := append([]byte(nil), sc.Bytes()...)
			select {
			case lines <- stdioLine{data: cp}:
			case <-scanStop:
				return
			}
		}
		if sErr := sc.Err(); sErr != nil {
			select {
			case lines <- stdioLine{err: sErr}:
			case <-scanStop:
			}
		}
	}()
	c.cmd = cmd
	c.stdin = stdin
	c.lines = lines
	c.scanStop = scanStop

	initCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	if _, err := c.roundTripStdioLocked(initCtx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "akes", "version": buildinfo.Version},
	}); err != nil {
		_ = c.closeStdioLocked()
		return fmt.Errorf("mcp %s initialize: %w", c.cfg.Name, err)
	}
	notif, _ := json.Marshal(rpcRequest{JSONRPC: "2.0", Method: "notifications/initialized"})
	if _, err := c.stdin.Write(append(notif, '\n')); err != nil {
		_ = c.closeStdioLocked()
		return fmt.Errorf("mcp %s initialized notification: %w", c.cfg.Name, err)
	}
	c.initialized = true
	return nil
}

func (c *Client) roundTripStdioLocked(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.reqSeq.Add(1)
	body, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}
	if _, err := c.stdin.Write(append(body, '\n')); err != nil {
		return nil, fmt.Errorf("mcp %s write: %w", c.cfg.Name, err)
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case ln, ok := <-c.lines:
			if !ok {
				return nil, fmt.Errorf("mcp %s stdio closed", c.cfg.Name)
			}
			if ln.err != nil {
				return nil, fmt.Errorf("mcp %s read: %w", c.cfg.Name, ln.err)
			}
			trimmed := bytes.TrimSpace(ln.data)
			if len(trimmed) == 0 {
				continue
			}
			var out rpcResponse
			if err := json.Unmarshal(trimmed, &out); err != nil {
				continue // skip non-JSON diagnostic lines if any
			}
			if out.ID != id {
				continue // skip server notifications or mismatched IDs
			}
			if out.Error != nil {
				return nil, fmt.Errorf("mcp %s error %d: %s", c.cfg.Name, out.Error.Code, out.Error.Message)
			}
			return out.Result, nil
		}
	}
}

// ListTools queries tools/list from the MCP server.
func (c *Client) ListTools(ctx context.Context) ([]RemoteTool, error) {
	raw, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var res struct {
		Tools []RemoteTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return res.Tools, nil
}

// CallTool invokes tools/call on the MCP server.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (any, error) {
	raw, err := c.call(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if err != nil {
		return nil, err
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return string(raw), nil
	}
	return parsed, nil
}

// RegisterTools registers discovered MCP tools in the AKES Tool Registry.
// Non-allowlisted tools are registered as AccessExecute so they never bypass server approvals.
func RegisterTools(ctx context.Context, reg *tools.Registry, client *Client) (int, error) {
	list, err := client.ListTools(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, rt := range list {
		toolName := fmt.Sprintf("mcp.%s.%s", client.cfg.Name, rt.Name)
		level := domain.AccessExecute
		if client.cfg.ReadOnlyTools[rt.Name] {
			level = domain.AccessRead
		}
		remoteName := rt.Name
		params := rt.InputSchema
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		// MCP discovery is dynamic: a duplicate name must not crash the process.
		// RegisterDynamic rejects it and keeps the already-registered tool.
		if err := reg.RegisterDynamic(tools.Tool{
			Name:        toolName,
			Description: rt.Description,
			AccessLevel: level,
			Timeout:     30 * time.Second,
			Parameters:  params,
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return client.CallTool(ctx, remoteName, args)
			},
		}); err != nil {
			if errors.Is(err, tools.ErrDuplicateTool) {
				fmt.Fprintf(os.Stderr, "mcp tool discovery: duplicate tool %q rejected: %v\n", toolName, err)
				continue
			}
			return count, err
		}
		count++
	}
	return count, nil
}
