package hybrid

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA
)

// WSConn is a minimal pure-Go RFC 6455 WebSocket connection with zero external dependencies.
type WSConn struct {
	conn     net.Conn
	br       *bufio.Reader
	isClient bool
	writeMu  sync.Mutex
	readMu   sync.Mutex
	closeMu  sync.Mutex
	closed   bool
}

// AcceptWebSocket upgrades an HTTP request into a server-side RFC 6455 WebSocket connection.
func AcceptWebSocket(w http.ResponseWriter, r *http.Request) (*WSConn, error) {
	if r.Method != http.MethodGet {
		return nil, errors.New("websocket handshake requires GET")
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || !headerContainsToken(r.Header.Get("Connection"), "upgrade") {
		return nil, errors.New("missing websocket upgrade headers")
	}
	if strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) != "13" {
		return nil, errors.New("unsupported Sec-WebSocket-Version (expected 13)")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		return nil, errors.New("missing Sec-WebSocket-Key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("http.ResponseWriter does not support hijacking")
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}

	accept := computeWebSocketAccept(key)
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := conn.Write([]byte(resp)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &WSConn{
		conn:     conn,
		br:       rw.Reader,
		isClient: false,
	}, nil
}

// DialWebSocket opens an outbound RFC 6455 WebSocket connection.
// Remote targets MUST use wss://; plain ws:// is permitted strictly on loopback addresses.
func DialWebSocket(ctx context.Context, wsURL string, headers http.Header, tlsCfg *tls.Config) (*WSConn, error) {
	u, err := url.Parse(strings.TrimSpace(wsURL))
	if err != nil {
		return nil, fmt.Errorf("invalid websocket url: %w", err)
	}
	host := u.Hostname()
	if host == "" {
		return nil, errors.New("websocket host is required")
	}
	switch u.Scheme {
	case "wss":
	case "ws":
		if !isLoopbackURLHost(host) {
			return nil, errors.New("remote client bridges must use wss:// (ws:// is limited to loopback)")
		}
	default:
		return nil, fmt.Errorf("unsupported websocket scheme %q", u.Scheme)
	}

	port := u.Port()
	if port == "" {
		if u.Scheme == "wss" {
			port = "443"
		} else {
			port = "80"
		}
	}
	addr := net.JoinHostPort(host, port)

	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if u.Scheme == "wss" {
		cfg := tlsCfg
		if cfg == nil {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
		} else {
			cfg = cfg.Clone()
			if cfg.ServerName == "" {
				cfg.ServerName = host
			}
		}
		td := &tls.Dialer{NetDialer: dialer, Config: cfg}
		conn, err = td.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}

	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		_ = conn.Close()
		return nil, err
	}
	secKey := base64.StdEncoding.EncodeToString(nonce)

	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}

	var reqBuf strings.Builder
	reqBuf.WriteString("GET " + path + " HTTP/1.1\r\n")
	reqBuf.WriteString("Host: " + u.Host + "\r\n")
	reqBuf.WriteString("Upgrade: websocket\r\n")
	reqBuf.WriteString("Connection: Upgrade\r\n")
	reqBuf.WriteString("Sec-WebSocket-Key: " + secKey + "\r\n")
	reqBuf.WriteString("Sec-WebSocket-Version: 13\r\n")
	for k, vals := range headers {
		for _, v := range vals {
			cleanK := strings.ReplaceAll(strings.ReplaceAll(k, "\r", ""), "\n", "")
			cleanV := strings.ReplaceAll(strings.ReplaceAll(v, "\r", ""), "\n", "")
			reqBuf.WriteString(cleanK + ": " + cleanV + "\r\n")
		}
	}
	reqBuf.WriteString("\r\n")

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}
	if _, err := conn.Write([]byte(reqBuf.String())); err != nil {
		_ = conn.Close()
		return nil, err
	}

	br := bufio.NewReader(conn)
	dummyReq, _ := http.NewRequest(http.MethodGet, wsURL, nil)
	resp, err := http.ReadResponse(br, dummyReq)
	_ = conn.SetDeadline(time.Time{})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("websocket handshake rejected with HTTP %d", resp.StatusCode)
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != computeWebSocketAccept(secKey) {
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, errors.New("invalid Sec-WebSocket-Accept from server")
	}

	return &WSConn{
		conn:     conn,
		br:       br,
		isClient: true,
	}, nil
}

// ReadEnvelope reads the next JSON BridgeEnvelope from the WebSocket stream, automatically handling Ping/Pong/Close.
func (c *WSConn) ReadEnvelope(ctx context.Context) (BridgeEnvelope, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	for {
		if deadline, ok := ctx.Deadline(); ok {
			_ = c.conn.SetReadDeadline(deadline)
		} else {
			_ = c.conn.SetReadDeadline(time.Time{})
		}

		var msgBuf []byte
		var msgOpcode byte
		for {
			fin, op, payload, err := c.readFrame()
			if err != nil {
				return BridgeEnvelope{}, err
			}
			switch op {
			case opClose:
				_ = c.writeFrame(opClose, nil)
				_ = c.Close()
				return BridgeEnvelope{}, io.EOF
			case opPing:
				_ = c.writeFrame(opPong, payload)
				continue
			case opPong:
				continue
			case opText, opBinary, opContinuation:
				if op != opContinuation {
					msgOpcode = op
				}
				if len(msgBuf)+len(payload) > MaxPayloadBytes {
					return BridgeEnvelope{}, errors.New("websocket message exceeded MaxPayloadBytes")
				}
				msgBuf = append(msgBuf, payload...)
				if fin {
					if msgOpcode != opText && msgOpcode != opBinary {
						return BridgeEnvelope{}, fmt.Errorf("unexpected opcode %d", msgOpcode)
					}
					var env BridgeEnvelope
					if err := json.Unmarshal(msgBuf, &env); err != nil {
						return BridgeEnvelope{}, err
					}
					return env, nil
				}
			default:
				return BridgeEnvelope{}, fmt.Errorf("unsupported websocket opcode 0x%x", op)
			}
		}
	}
}

// WriteEnvelope marshals env as JSON and sends it as a single WebSocket text frame.
func (c *WSConn) WriteEnvelope(env BridgeEnvelope) error {
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	if len(data) > MaxPayloadBytes {
		return errors.New("envelope exceeds MaxPayloadBytes")
	}
	return c.writeFrame(opText, data)
}

// Close closes the underlying connection idempotently.
func (c *WSConn) Close() error {
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return nil
	}
	c.closed = true
	c.closeMu.Unlock()
	_ = c.writeFrame(opClose, nil)
	return c.conn.Close()
}

func (c *WSConn) readFrame() (fin bool, op byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin = hdr[0]&0x80 != 0
	op = hdr[0] & 0x0F
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7F)

	// RFC 6455: server expects masked frames from clients; client expects unmasked frames from server.
	if !c.isClient && !masked {
		return false, 0, nil, errors.New("unmasked client websocket frame")
	}
	if c.isClient && masked {
		return false, 0, nil, errors.New("masked server websocket frame")
	}

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > MaxPayloadBytes {
		return false, 0, nil, fmt.Errorf("websocket frame too large (%d bytes)", length)
	}

	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(c.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}
	payload = make([]byte, length)
	if _, err := io.ReadFull(c.br, payload); err != nil {
		return false, 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}
	return fin, op, payload, nil
}

func (c *WSConn) writeFrame(op byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	header := make([]byte, 0, 14)
	header = append(header, 0x80|(op&0x0F))

	maskBit := byte(0)
	if c.isClient {
		maskBit = 0x80
	}
	n := len(payload)
	switch {
	case n < 126:
		header = append(header, maskBit|byte(n))
	case n <= 65535:
		header = append(header, maskBit|126, byte(n>>8), byte(n))
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		header = append(header, maskBit|127)
		header = append(header, ext[:]...)
	}

	var frame []byte
	if c.isClient {
		var maskKey [4]byte
		if _, err := rand.Read(maskKey[:]); err != nil {
			return err
		}
		header = append(header, maskKey[:]...)
		frame = make([]byte, len(header)+n)
		copy(frame, header)
		for i := range payload {
			frame[len(header)+i] = payload[i] ^ maskKey[i%4]
		}
	} else {
		frame = make([]byte, len(header)+n)
		copy(frame, header)
		copy(frame[len(header):], payload)
	}

	_ = c.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	_, err := c.conn.Write(frame)
	_ = c.conn.SetWriteDeadline(time.Time{})
	return err
}

func computeWebSocketAccept(key string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, key+wsGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func headerContainsToken(hdr, token string) bool {
	for _, part := range strings.Split(hdr, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

func isLoopbackURLHost(host string) bool {
	h := strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(host), "]"), "[")
	low := strings.ToLower(h)
	if low == "localhost" || strings.HasSuffix(low, ".local") || strings.HasSuffix(low, ".internal") {
		return true
	}
	addr, err := netip.ParseAddr(h)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() {
		return true
	}
	// Tailscale / CGNAT range 100.64.0.0/10
	if addr.Is4() {
		b := addr.As4()
		if b[0] == 100 && (b[1]&0xC0) == 64 {
			return true
		}
	}
	return false
}
