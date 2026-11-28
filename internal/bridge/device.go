package bridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	registrationTimeout = 5 * time.Second
	deviceWriteTimeout  = 2 * time.Second
	pingInterval        = 20 * time.Second
	pongTimeout         = 5 * time.Second
)

type device struct {
	id     string
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	// writeMu keeps the registration acknowledgement ahead of invocations
	// using the new catalog. Bridge.mu is only acquired inside this lock.
	writeMu sync.Mutex
	tools   map[string]*deviceTool
	pending *pendingCall
}

type pendingCall struct {
	id     string
	result chan deviceResult
}

func (b *Bridge) serveDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("device_id")
	token, ok := b.deviceTokens[id]
	if !ok || !authorized(r, token) {
		unauthorized(w)
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(maxMessageBytes)
	ctx, cancel := context.WithCancel(b.ctx)
	d := &device{id: id, conn: conn, ctx: ctx, cancel: cancel}
	defer func() {
		cancel()
		b.unpublish(d)
		_ = conn.CloseNow()
	}()

	first, stop := context.WithTimeout(ctx, registrationTimeout)
	messageType, data, err := conn.Read(first)
	stop()
	if err != nil {
		return
	}
	if messageType != websocket.MessageText || messageKind(data) != "register" {
		_ = d.reply(registrationReply{Type: "error", Code: "expected_register", Message: "First message must be register"})
		return
	}
	registered, err := b.register(d, data)
	if err != nil || !registered {
		return
	}

	go d.heartbeat()
	for {
		messageType, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if messageType != websocket.MessageText {
			return
		}
		switch messageKind(data) {
		case "register":
			if _, err := b.register(d, data); err != nil {
				return
			}
		case "result":
			var result deviceResult
			if err := json.Unmarshal(data, &result); err != nil {
				return
			}
			b.receiveResult(d, result)
		default:
			if err := d.reply(registrationReply{Type: "error", Code: "invalid_message", Message: "Expected register or result"}); err != nil {
				return
			}
		}
	}
}

func messageKind(data []byte) string {
	var header struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(data, &header)
	return header.Type
}

func (b *Bridge) register(d *device, data []byte) (bool, error) {
	tools, err := parseManifest(data, d.id)
	if err == nil {
		err = checkMCPSchemas(d.id, tools)
	}
	if err != nil {
		b.log.Warn("device registration rejected", "device_id", d.id, "error", err)
		return false, d.reply(registrationReply{Type: "error", Code: "invalid_manifest", Message: err.Error()})
	}

	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	if !b.publish(d, tools) {
		return false, d.ctx.Err()
	}
	if err := d.writeReply(registrationReply{Type: "registered"}); err != nil {
		return false, err
	}
	b.log.Info("device registered", "device_id", d.id, "tools", len(tools))
	return true, nil
}

func (d *device) reply(reply registrationReply) error {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	return d.writeReply(reply)
}

// writeReply is called with writeMu held.
func (d *device) writeReply(reply registrationReply) error {
	ctx, cancel := context.WithTimeout(d.ctx, deviceWriteTimeout)
	defer cancel()
	data, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	if len(data) > maxMessageBytes {
		data = []byte(`{"type":"error","code":"invalid_manifest","message":"Registration was rejected"}`)
	}
	return d.conn.Write(ctx, websocket.MessageText, data)
}

func (d *device) heartbeat() {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(d.ctx, pongTimeout)
			err := d.conn.Ping(ctx)
			cancel()
			if err != nil {
				d.cancel()
				return
			}
		}
	}
}

func (b *Bridge) receiveResult(d *device, result deviceResult) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.devices[d.id] != d || d.pending == nil || d.pending.id != result.RequestID {
		return
	}
	select {
	case d.pending.result <- result:
	default:
	}
}

func (b *Bridge) callTool(ctx context.Context, id, name string, raw json.RawMessage) *mcp.CallToolResult {
	b.mu.RLock()
	d := b.devices[id]
	if d == nil {
		b.mu.RUnlock()
		return toolError("Device is offline")
	}
	tool := d.tools[name]
	b.mu.RUnlock()
	if tool == nil {
		return toolError("Tool is no longer registered")
	}

	args := bytes.TrimSpace(raw)
	if len(args) == 0 {
		args = []byte("{}")
	}
	if args[0] != '{' || len(args) > maxMessageBytes {
		return toolError("Arguments must be a JSON object within the device message limit")
	}
	if err := tool.validateArguments(args); err != nil {
		return toolError("Invalid arguments. " + err.Error())
	}

	pending := &pendingCall{id: rand.Text(), result: make(chan deviceResult, 1)}
	data, err := json.Marshal(invocation{Type: "invoke", RequestID: pending.id, Tool: name, Arguments: args})
	if err != nil || len(data) > maxMessageBytes {
		return toolError("Invocation exceeds the device message limit")
	}

	callCtx, cancel := context.WithTimeout(ctx, b.callTimeout)
	defer cancel()
	if err := b.sendInvocation(callCtx, d, name, tool, pending, data); err != nil {
		return toolError(err.Error())
	}
	defer func() {
		b.mu.Lock()
		d.pending = nil
		b.mu.Unlock()
	}()

	select {
	case result := <-pending.result:
		return toMCPResult(result)
	case <-d.ctx.Done():
		// A finished result can arrive immediately before the socket closes.
		select {
		case result := <-pending.result:
			return toMCPResult(result)
		default:
			return toolError("Device disconnected during the call. Execution status is unknown")
		}
	case <-callCtx.Done():
		// The ESP32 may still be executing. Retire this socket so a new
		// invocation cannot overlap an unfinished command on the same session.
		d.cancel()
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			b.log.Warn("device call timed out", "device_id", id, "tool", name, "request_id", pending.id)
			return toolError("Device call timed out. Execution status is unknown")
		}
		return toolError("Call was canceled. Execution status is unknown")
	}
}

func (b *Bridge) sendInvocation(ctx context.Context, d *device, name string, tool *deviceTool, pending *pendingCall, data []byte) error {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()

	b.mu.Lock()
	var err error
	switch {
	case b.devices[d.id] != d || d.ctx.Err() != nil:
		err = errors.New("device connection changed or went offline")
	case d.tools[name] != tool:
		err = errors.New("tool definition changed during the call")
	case d.pending != nil:
		err = errors.New("device is busy")
	case ctx.Err() != nil:
		err = errors.New("call expired before sending")
	default:
		d.pending = pending
	}
	b.mu.Unlock()
	if err != nil {
		return err
	}

	if err := d.conn.Write(ctx, websocket.MessageText, data); err != nil {
		d.cancel()
		b.log.Warn("device command write failed", "device_id", d.id, "request_id", pending.id, "error", err)
		return errors.New("command delivery failed. Execution status is unknown")
	}
	return nil
}

func toMCPResult(result deviceResult) *mcp.CallToolResult {
	if result.OK == nil {
		return toolError("Device response is missing ok")
	}
	if !*result.OK {
		if result.Error == "" {
			return toolError("Device reported a failed command")
		}
		return toolError(result.Error)
	}
	if len(result.Data) == 0 || result.Data[0] != '{' {
		return toolError("Device response must contain a data object")
	}
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(result.Data)}},
		StructuredContent: result.Data,
	}
}

func toolError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: message}},
		IsError: true,
	}
}
