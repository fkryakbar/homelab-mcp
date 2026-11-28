package bridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	protocolVersion = 1
	maxMessageBytes = 12 << 10
	inputSchemaURL  = "https://homelab.invalid/tool-schema"
)

type manifest struct {
	Version     int        `json:"version"`
	DeviceID    string     `json:"device_id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Tools       []toolSpec `json:"tools"`
}

type toolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type deviceTool struct {
	description string
	inputSchema json.RawMessage
	schema      *jsonschema.Schema
}

type manifestOnlyLoader struct{}

func (manifestOnlyLoader) Load(string) (any, error) {
	return nil, errors.New("input_schema references must be local to the schema")
}

type registrationReply struct {
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

type invocation struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

type deviceResult struct {
	RequestID string          `json:"request_id"`
	OK        *bool           `json:"ok"`
	Data      json.RawMessage `json:"data"`
	Error     string          `json:"error"`
}

func parseManifest(data []byte, id string) (map[string]*deviceTool, error) {
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("invalid registration JSON")
	}
	if m.Version != protocolVersion {
		return nil, fmt.Errorf("expected protocol version %d", protocolVersion)
	}
	if m.DeviceID != id {
		return nil, fmt.Errorf("device_id must match the authenticated WebSocket route")
	}
	if strings.TrimSpace(m.Name) == "" || strings.TrimSpace(m.Description) == "" || m.Tools == nil {
		return nil, fmt.Errorf("registration requires a name, description, and tools array")
	}

	tools := make(map[string]*deviceTool, len(m.Tools))
	for _, spec := range m.Tools {
		if !validName(spec.Name) {
			return nil, fmt.Errorf("invalid tool name %q", spec.Name)
		}
		if tools[spec.Name] != nil {
			return nil, fmt.Errorf("duplicate tool name %q", spec.Name)
		}
		if strings.TrimSpace(spec.Description) == "" {
			return nil, fmt.Errorf("tool %q requires a description", spec.Name)
		}

		schema, err := jsonschema.UnmarshalJSON(bytes.NewReader(spec.InputSchema))
		root, ok := schema.(map[string]any)
		if err != nil || !ok || root["type"] != "object" {
			return nil, fmt.Errorf("tool %q requires a JSON Schema of type object", spec.Name)
		}
		compiler := jsonschema.NewCompiler()
		compiler.UseLoader(manifestOnlyLoader{})
		if err := compiler.AddResource(inputSchemaURL, root); err != nil {
			return nil, fmt.Errorf("invalid input_schema for tool %q: %w", spec.Name, err)
		}
		resolved, err := compiler.Compile(inputSchemaURL)
		if err != nil {
			return nil, fmt.Errorf("invalid input_schema for tool %q: %w", spec.Name, err)
		}
		schemaJSON, err := json.Marshal(root)
		if err != nil {
			return nil, fmt.Errorf("cannot encode input_schema for tool %q: %w", spec.Name, err)
		}
		tools[spec.Name] = &deviceTool{
			description: fmt.Sprintf("%s\nPerangkat %s (%s). %s", spec.Description, m.Name, id, m.Description),
			inputSchema: schemaJSON,
			schema:      resolved,
		}
	}
	return tools, nil
}

func (t *deviceTool) validateArguments(args json.RawMessage) error {
	values, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	if err != nil {
		return err
	}
	return t.schema.Validate(values)
}
