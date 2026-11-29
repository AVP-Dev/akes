package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/AVP-Dev/akes/internal/domain"
	"github.com/AVP-Dev/akes/internal/security"
	"github.com/AVP-Dev/akes/internal/tools"
)

// ServerConfig configures an HTTP/JSON-RPC MCP server.
type ServerConfig struct {
	Name              string
	URL               string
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

// Client is a pure-Go JSON-RPC 2.0 MCP client over SSRF-safe HTTP.
type Client struct {
	cfg        ServerConfig
	httpClient *http.Client
	reqSeq     atomic.Int64
}

// NewClient constructs an SSRF-safe MCP HTTP client.
func NewClient(cfg ServerConfig) (*Client, error) {
	if strings.TrimSpace(cfg.Name) == "" {
		return nil, errors.New("mcp server name is required")
	}
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, errors.New("mcp server url is required")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	hc := security.NewSafeHTTPClient(security.OutboundPolicy{
		AllowPrivateNetwork: cfg.AllowLocalNetwork,
		AllowPlainHTTP:      cfg.AllowLocalNetwork,
		Timeout:             timeout,
	})
	return &Client{cfg: cfg, httpClient: hc}, nil
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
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
		if err := reg.Register(tools.Tool{
			Name:        toolName,
			Description: rt.Description,
			AccessLevel: level,
			Timeout:     30 * time.Second,
			Parameters:  params,
			Handler: func(ctx context.Context, args map[string]any) (any, error) {
				return client.CallTool(ctx, remoteName, args)
			},
		}); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}
