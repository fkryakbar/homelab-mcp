package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var mcpImplementation = mcp.Implementation{Name: "homelab-mcp", Version: "0.1.0"}

type Bridge struct {
	ctx    context.Context
	cancel context.CancelFunc
	close  sync.Once
	log    *slog.Logger
	mux    *http.ServeMux
	mcp    *mcp.Server

	mcpToken     [sha256.Size]byte
	deviceTokens map[string][sha256.Size]byte
	callTimeout  time.Duration

	// mu protects the active device map, each device's tools and pending call,
	// and the visibility of a complete catalog update in tools/list.
	mu      sync.RWMutex
	devices map[string]*device
}

func New(cfg Config, logger *slog.Logger) (*Bridge, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &Bridge{
		ctx:          ctx,
		cancel:       cancel,
		log:          logger,
		mux:          http.NewServeMux(),
		mcpToken:     sha256.Sum256([]byte(cfg.MCPToken)),
		deviceTokens: make(map[string][sha256.Size]byte, len(cfg.DeviceTokens)),
		callTimeout:  5 * time.Second,
		devices:      make(map[string]*device),
	}
	for id, token := range cfg.DeviceTokens {
		b.deviceTokens[id] = sha256.Sum256([]byte(token))
	}

	b.mcp = mcp.NewServer(&mcpImplementation, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}},
	})
	b.mcp.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				b.mu.RLock()
				defer b.mu.RUnlock()
			}
			return next(ctx, method, req)
		}
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return b.mcp
	}, &mcp.StreamableHTTPOptions{JSONResponse: true, MaxRequestBodyBytes: 64 << 10})

	b.mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r, b.mcpToken) {
			unauthorized(w)
			return
		}
		handler.ServeHTTP(w, r)
	})
	b.mux.HandleFunc("GET /devices/{device_id}/ws", b.serveDevice)
	b.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	return b, nil
}

func (b *Bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Hermes and the ESP32 connect as native clients without an Origin header.
	if len(r.Header.Values("Origin")) != 0 {
		http.Error(w, "Origin is not allowed", http.StatusForbidden)
		return
	}
	if b.ctx.Err() != nil {
		http.Error(w, "Bridge is shutting down", http.StatusServiceUnavailable)
		return
	}
	b.mux.ServeHTTP(w, r)
}

func (b *Bridge) Close() {
	b.close.Do(func() {
		b.cancel()
		for session := range b.mcp.Sessions() {
			_ = session.Close()
		}
	})
}

func authorized(r *http.Request, expected [sha256.Size]byte) bool {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return false
	}
	parts := strings.Fields(headers[0])
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return false
	}
	actual := sha256.Sum256([]byte(parts[1]))
	return subtle.ConstantTimeCompare(actual[:], expected[:]) == 1
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="homelab"`)
	http.Error(w, "Unauthorized", http.StatusUnauthorized)
}

func toolName(id, name string) string {
	return id + "__" + name
}

func (t *deviceTool) mcpDefinition(id, name string) *mcp.Tool {
	return &mcp.Tool{
		Name:        toolName(id, name),
		Description: t.description,
		InputSchema: t.inputSchema,
	}
}

func checkMCPSchemas(id string, tools map[string]*deviceTool) (err error) {
	// AddTool panics on an incompatible schema. Check on a private server so
	// a rejected definition cannot interrupt an update to the live catalog.
	checker := mcp.NewServer(&mcpImplementation, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	defer func() {
		if failure := recover(); failure != nil {
			err = fmt.Errorf("invalid MCP tool definition: %v", failure)
		}
	}()
	for name, tool := range tools {
		checker.AddTool(tool.mcpDefinition(id, name), nil)
	}
	return nil
}

func (b *Bridge) publish(d *device, tools map[string]*deviceTool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if d.ctx.Err() != nil {
		return false
	}

	id := d.id
	var oldTools map[string]*deviceTool
	previous := b.devices[id]
	if previous != nil {
		oldTools = previous.tools
		if previous != d {
			previous.cancel()
		}
	}

	for name, tool := range tools {
		old := oldTools[name]
		if old != nil && old.description == tool.description && bytes.Equal(old.inputSchema, tool.inputSchema) {
			tools[name] = old
			continue
		}
		b.mcp.AddTool(tool.mcpDefinition(id, name), func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return b.callTool(ctx, id, name, req.Params.Arguments), nil
		})
	}
	b.removeTools(id, oldTools, tools)
	d.tools = tools
	b.devices[id] = d
	return true
}

// removeTools is called with mu held.
func (b *Bridge) removeTools(id string, old, keep map[string]*deviceTool) {
	var removed []string
	for name := range old {
		if keep[name] == nil {
			removed = append(removed, toolName(id, name))
		}
	}
	if len(removed) != 0 {
		b.mcp.RemoveTools(removed...)
	}
}

func (b *Bridge) unpublish(d *device) {
	b.mu.Lock()
	if b.devices[d.id] != d {
		b.mu.Unlock()
		return
	}
	delete(b.devices, d.id)
	b.removeTools(d.id, d.tools, nil)
	b.mu.Unlock()
	b.log.Info("device disconnected", "device_id", d.id)
}
