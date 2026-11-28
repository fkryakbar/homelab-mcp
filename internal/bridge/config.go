package bridge

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
)

const defaultListenAddr = "127.0.0.1:8080"

var (
	namePattern   = regexp.MustCompile(`^[a-z0-9]+(_[a-z0-9]+)*$`)
	bearerPattern = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)
)

type Config struct {
	ListenAddr   string
	MCPToken     string
	DeviceTokens map[string]string
}

func ConfigFromEnv() (Config, error) {
	cfg := Config{
		ListenAddr: os.Getenv("HOMELAB_LISTEN_ADDR"),
		MCPToken:   os.Getenv("HOMELAB_MCP_TOKEN"),
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = defaultListenAddr
	}
	if raw := os.Getenv("HOMELAB_DEVICE_TOKENS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.DeviceTokens); err != nil || cfg.DeviceTokens == nil {
			return Config{}, fmt.Errorf("HOMELAB_DEVICE_TOKENS must be a JSON object mapping device IDs to tokens")
		}
	}
	return cfg, nil
}

func validName(name string) bool {
	return len(name) <= 24 && namePattern.MatchString(name)
}

func (cfg Config) validate() error {
	if !bearerPattern.MatchString(cfg.MCPToken) {
		return fmt.Errorf("HOMELAB_MCP_TOKEN must contain a valid bearer token")
	}
	seen := map[string]bool{cfg.MCPToken: true}
	for id, token := range cfg.DeviceTokens {
		if !validName(id) {
			return fmt.Errorf("invalid device ID %q in HOMELAB_DEVICE_TOKENS", id)
		}
		if !bearerPattern.MatchString(token) {
			return fmt.Errorf("invalid bearer token for device %q", id)
		}
		if seen[token] {
			return fmt.Errorf("bearer token for device %q is shared with another credential", id)
		}
		seen[token] = true
	}
	return nil
}
