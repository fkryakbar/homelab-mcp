package bridge

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	testMCPToken  = "mcp-test-token"
	roomToken     = "room-test-token"
	livingToken   = "living-test-token"
	emptySchema   = `{"type":"object","additionalProperties":false}`
	booleanSchema = `{"type":"object","properties":{"on":{"type":"boolean"}},"required":["on"],"additionalProperties":false}`
	modeSchema    = `{"type":"object","properties":{"mode":{"enum":["on","off"]}},"required":["mode"],"additionalProperties":false}`
)

func TestDynamicCatalogAndToolCalls(t *testing.T) {
	server := testServer(t, 5*time.Second)
	client, changes := connectMCP(t, server)
	assertCatalog(t, client)

	room := connectDevice(t, server, "kamar", roomToken)
	registerDevice(t, room, "kamar", "registered", ledTool("get_led", emptySchema), ledTool("set_led", booleanSchema))
	tools := awaitCatalog(t, client, changes, "kamar__get_led", "kamar__set_led")
	if !strings.Contains(tools[0].Description, "Lampu kamar") {
		t.Fatalf("tool description is missing the device name: %q", tools[0].Description)
	}
	living := connectDevice(t, server, "ruang", livingToken)
	registerDevice(t, living, "ruang", "registered", ledTool("set_led", booleanSchema))
	awaitCatalog(t, client, changes, "kamar__get_led", "kamar__set_led", "ruang__set_led")

	checkToolError(t, call(t, client, "kamar__set_led", map[string]any{"on": "true"}), "Invalid arguments")
	result := startCall(t, client, "ruang__set_led", map[string]any{"on": true})
	invoke := readInvocation(t, living, "set_led", `{"on":true}`)
	writeWS(t, living, map[string]any{"type": "result", "request_id": "unrelated", "ok": false, "error": "wrong call"})
	writeWS(t, living, map[string]any{"type": "result", "request_id": invoke.RequestID, "ok": true, "data": map[string]bool{"on": true}})
	received := receiveCall(t, result)
	value, err := json.Marshal(received.StructuredContent)
	if err != nil || received.IsError || string(value) != `{"on":true}` || len(received.Content) != 1 {
		t.Fatalf("unexpected MCP result: %+v, marshaled data %s, error %v", received, value, err)
	}

	registerDevice(t, room, "kamar", "registered", ledTool("status", emptySchema), ledTool("set_led", modeSchema))
	tools = awaitCatalog(t, client, changes, "kamar__set_led", "kamar__status", "ruang__set_led")
	schema, err := json.Marshal(tools[0].InputSchema)
	if err != nil || !strings.Contains(string(schema), `"mode"`) {
		t.Fatalf("updated schema = %s, error %v", schema, err)
	}
	checkToolError(t, call(t, client, "kamar__set_led", map[string]any{"on": false}), "Invalid arguments")

	registerDevice(t, room, "kamar", "error", ledTool("status", emptySchema), ledTool("status", emptySchema))
	assertCatalog(t, client, "kamar__set_led", "kamar__status", "ruang__set_led")

	_ = room.CloseNow()
	awaitCatalog(t, client, changes, "ruang__set_led")
}

func TestCallTimeoutAndReconnect(t *testing.T) {
	server := testServer(t, 250*time.Millisecond)
	client, changes := connectMCP(t, server)
	room := connectDevice(t, server, "kamar", roomToken)
	registerDevice(t, room, "kamar", "registered", ledTool("get_led", emptySchema))
	awaitCatalog(t, client, changes, "kamar__get_led")

	result := startCall(t, client, "kamar__get_led", nil)
	readInvocation(t, room, "get_led", `{}`)
	checkToolError(t, receiveCall(t, result), "timed out")
	awaitCatalog(t, client, changes)

	room = connectDevice(t, server, "kamar", roomToken)
	registerDevice(t, room, "kamar", "registered", ledTool("get_led", emptySchema))
	awaitCatalog(t, client, changes, "kamar__get_led")
}

func TestReconnectWithCallPending(t *testing.T) {
	server := testServer(t, 5*time.Second)
	client, changes := connectMCP(t, server)
	room := connectDevice(t, server, "kamar", roomToken)
	registerDevice(t, room, "kamar", "registered", ledTool("set_led", booleanSchema))
	awaitCatalog(t, client, changes, "kamar__set_led")

	result := startCall(t, client, "kamar__set_led", map[string]bool{"on": true})
	readInvocation(t, room, "set_led", `{"on":true}`)
	checkToolError(t, call(t, client, "kamar__set_led", map[string]bool{"on": false}), "busy")

	replacement := connectDevice(t, server, "kamar", roomToken)
	registerDevice(t, replacement, "kamar", "error", ledTool("get_led", `{"type":"array"}`))
	assertCatalog(t, client, "kamar__set_led")

	replacement = connectDevice(t, server, "kamar", roomToken)
	registerDevice(t, replacement, "kamar", "registered", ledTool("get_led", emptySchema))
	checkToolError(t, receiveCall(t, result), "disconnected")
	awaitCatalog(t, client, changes, "kamar__get_led")

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, _, err := room.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("old connection should have closed after takeover, read error %v", err)
	}
	result = startCall(t, client, "kamar__get_led", nil)
	invoke := readInvocation(t, replacement, "get_led", `{}`)
	writeWS(t, replacement, map[string]any{"type": "result", "request_id": invoke.RequestID, "ok": false, "error": "LED unavailable"})
	checkToolError(t, receiveCall(t, result), "LED unavailable")
	assertCatalog(t, client, "kamar__get_led")
}

func TestAuthAndRegistration(t *testing.T) {
	server := testServer(t, 5*time.Second)

	for _, tc := range []struct {
		path   string
		token  string
		origin string
		status int
	}{
		{path: "/mcp", status: http.StatusUnauthorized},
		{path: "/mcp", token: roomToken, status: http.StatusUnauthorized},
		{path: "/devices/kamar/ws", token: livingToken, status: http.StatusUnauthorized},
		{path: "/devices/kamar/ws", token: testMCPToken, status: http.StatusUnauthorized},
		{path: "/mcp", token: testMCPToken, origin: "https://example.com", status: http.StatusForbidden},
		{path: "/devices/kamar/ws", token: roomToken, origin: "https://example.com", status: http.StatusForbidden},
		{path: "/healthz", status: http.StatusOK},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != tc.status {
			t.Errorf("GET %s status %d, want %d", tc.path, res.StatusCode, tc.status)
		}
	}

	client, _ := connectMCP(t, server)
	for _, schema := range []string{
		`{"type":"object","properties":{"on":{"type":"invalid"}}}`,
		`{"type":"object","$ref":"https://example.com/schema"}`,
		`{"type":"object","properties":{"on":{"type":"boolean","x-mcp-header":true}}}`,
	} {
		room := connectDevice(t, server, "kamar", roomToken)
		registerDevice(t, room, "kamar", "error", ledTool("set_led", schema))
		assertCatalog(t, client)
	}
	room := connectDevice(t, server, "kamar", roomToken)
	registerDevice(t, room, "ruang", "error", ledTool("get_led", emptySchema))
	assertCatalog(t, client)
}

func testServer(t *testing.T, timeout time.Duration) *httptest.Server {
	t.Helper()
	bridge, err := New(Config{
		MCPToken:     testMCPToken,
		DeviceTokens: map[string]string{"kamar": roomToken, "ruang": livingToken},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	bridge.callTimeout = timeout
	server := httptest.NewServer(bridge)
	t.Cleanup(func() {
		bridge.Close()
		server.Close()
	})
	return server
}

type testBearerTransport struct {
	streamReady chan<- struct{}
}

func (t testBearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	next := req.Clone(req.Context())
	next.Header.Set("Authorization", "Bearer "+testMCPToken)
	res, err := http.DefaultTransport.RoundTrip(next)
	if err == nil && req.Method == http.MethodGet && res.StatusCode == http.StatusOK {
		select {
		case t.streamReady <- struct{}{}:
		default:
		}
	}
	return res, err
}

func connectMCP(t *testing.T, server *httptest.Server) (*mcp.ClientSession, <-chan struct{}) {
	t.Helper()
	changes := make(chan struct{}, 8)
	streamReady := make(chan struct{}, 1)
	client := mcp.NewClient(&mcp.Implementation{Name: "bridge-test", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case changes <- struct{}{}:
			default:
			}
		},
	})
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint:   server.URL + "/mcp",
		HTTPClient: &http.Client{Transport: testBearerTransport{streamReady: streamReady}},
		MaxRetries: -1,
	}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	if caps := session.InitializeResult().Capabilities; caps == nil || caps.Tools == nil || !caps.Tools.ListChanged {
		t.Fatalf("tools.listChanged was not advertised: %+v", caps)
	}
	select {
	case <-streamReady:
	case <-time.After(3 * time.Second):
		t.Fatal("MCP client did not open its notification stream")
	}
	return session, changes
}

func connectDevice(t *testing.T, server *httptest.Server, id, token string) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/devices/" + id + "/ws"
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func ledTool(name, schema string) toolSpec {
	return toolSpec{Name: name, Description: "Operasikan LED.", InputSchema: json.RawMessage(schema)}
}

func registerDevice(t *testing.T, conn *websocket.Conn, id, want string, tools ...toolSpec) {
	t.Helper()
	writeWS(t, conn, map[string]any{
		"type": "register", "version": 1, "device_id": id, "name": "Lampu " + id, "description": "LED rumah.", "tools": tools,
	})
	var reply registrationReply
	readWS(t, conn, &reply)
	if reply.Type != want {
		t.Fatalf("registration reply = %+v, want %q", reply, want)
	}
}

func writeWS(t *testing.T, conn *websocket.Conn, msg any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, conn, msg); err != nil {
		t.Fatal(err)
	}
}

func readWS(t *testing.T, conn *websocket.Conn, msg any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := wsjson.Read(ctx, conn, msg); err != nil {
		t.Fatal(err)
	}
}

func readInvocation(t *testing.T, conn *websocket.Conn, tool, args string) invocation {
	t.Helper()
	var req invocation
	readWS(t, conn, &req)
	if req.Type != "invoke" || req.Tool != tool || req.RequestID == "" || string(req.Arguments) != args {
		t.Fatalf("unexpected device command: %+v", req)
	}
	return req
}

func listTools(t *testing.T, client *mcp.ClientSession) ([]string, []*mcp.Tool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	res, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(res.Tools, func(a, b *mcp.Tool) int { return strings.Compare(a.Name, b.Name) })
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names, res.Tools
}

func assertCatalog(t *testing.T, client *mcp.ClientSession, want ...string) {
	t.Helper()
	names, _ := listTools(t, client)
	if !slices.Equal(names, want) {
		t.Fatalf("catalog = %v, want %v", names, want)
	}
}

func awaitCatalog(t *testing.T, client *mcp.ClientSession, changes <-chan struct{}, want ...string) []*mcp.Tool {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case <-changes:
			names, tools := listTools(t, client)
			if slices.Equal(names, want) {
				return tools
			}
		case <-deadline.C:
			t.Fatalf("did not receive tools/list_changed for catalog %v", want)
		}
	}
}

type callOutcome struct {
	result *mcp.CallToolResult
	err    error
}

func startCall(t *testing.T, client *mcp.ClientSession, name string, args any) <-chan callOutcome {
	t.Helper()
	done := make(chan callOutcome, 1)
	go func() {
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		done <- callOutcome{result: res, err: err}
	}()
	return done
}

func receiveCall(t *testing.T, done <-chan callOutcome) *mcp.CallToolResult {
	t.Helper()
	res := <-done
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.result
}

func call(t *testing.T, client *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	t.Helper()
	return receiveCall(t, startCall(t, client, name, args))
}

func checkToolError(t *testing.T, result *mcp.CallToolResult, want string) {
	t.Helper()
	if !result.IsError || len(result.Content) != 1 {
		t.Fatalf("expected tool error, got %+v", result)
	}
	content, ok := result.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(content.Text, want) {
		t.Fatalf("error content = %+v, want %q", content, want)
	}
}
