package bridge

import "testing"

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("HOMELAB_LISTEN_ADDR", "")
	t.Setenv("HOMELAB_MCP_TOKEN", "hermes-token")
	t.Setenv("HOMELAB_DEVICE_TOKENS", `{"kamar":"room-token","ruang":"living-token"}`)

	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.MCPToken != "hermes-token" || cfg.DeviceTokens["kamar"] != "room-token" || len(cfg.DeviceTokens) != 2 {
		t.Fatal("environment credentials were not loaded")
	}
	if cfg.ListenAddr != "127.0.0.1:8080" {
		t.Fatalf("default listen address = %q", cfg.ListenAddr)
	}

	t.Setenv("HOMELAB_LISTEN_ADDR", "0.0.0.0:8080")
	cfg, err = ConfigFromEnv()
	if err != nil || cfg.ListenAddr != "0.0.0.0:8080" {
		t.Fatalf("container listen address = %q, error = %v", cfg.ListenAddr, err)
	}

	t.Setenv("HOMELAB_DEVICE_TOKENS", "null")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("expected a device token mapping")
	}
}

func TestInvalidCredentials(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"missing token", Config{}},
		{"bad token syntax", Config{MCPToken: "a b"}},
		{"shared token", Config{MCPToken: "mcp", DeviceTokens: map[string]string{"kamar": "mcp"}}},
		{"duplicate device token", Config{MCPToken: "mcp", DeviceTokens: map[string]string{"kamar": "dup", "ruang": "dup"}}},
		{"invalid ID", Config{MCPToken: "mcp", DeviceTokens: map[string]string{"kamar__1": "device"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.validate(); err == nil {
				t.Fatal("expected invalid credentials to be rejected")
			}
		})
	}
}
