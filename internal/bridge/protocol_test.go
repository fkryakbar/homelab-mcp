package bridge

import (
	"strings"
	"testing"
)

func TestManifestSchema(t *testing.T) {
	data := `{
		"type": "register",
		"version": 1,
		"device_id": "kamar",
		"name": "Lampu kamar",
		"description": "LED untuk pengujian.",
		"tools": [{
			"name": "set_level",
			"description": "Atur level.",
			"input_schema": {
				"type":"object",
				"properties":{"level":{"type":"integer","minimum":0,"maximum":9007199254740992}},
				"required":["level"],
				"additionalProperties":false
			}
		}]
	}`
	tools, err := parseManifest([]byte(data), "kamar")
	if err != nil {
		t.Fatal(err)
	}
	tool := tools["set_level"]
	if tool == nil || !strings.Contains(tool.description, "Lampu kamar") {
		t.Fatalf("unexpected catalog: %+v", tools)
	}
	if err := tool.validateArguments([]byte(`{"level":9007199254740992}`)); err != nil {
		t.Fatalf("integer level should pass validation: %v", err)
	}
	if err := tool.validateArguments([]byte(`{"level":9007199254740993}`)); err == nil {
		t.Fatal("level over maximum should be rejected")
	}
	if err := tool.validateArguments([]byte(`{"level":"50"}`)); err == nil {
		t.Fatal("numeric strings should be rejected")
	}
	if tools, err := parseManifest([]byte(data), "ruang"); err == nil || tools != nil {
		t.Fatal("registration must use the authenticated device ID")
	}
}

func TestEmptyManifestClearsCatalog(t *testing.T) {
	tools, err := parseManifest([]byte(`{"version":1,"device_id":"kamar","name":"Lampu","description":"LED","tools":[]}`), "kamar")
	if err != nil || tools == nil || len(tools) != 0 {
		t.Fatalf("empty tools list = %v, error %v", tools, err)
	}
}

func TestManifestRejectsExternalSchemaReference(t *testing.T) {
	data := `{
		"version":1,
		"device_id":"kamar",
		"name":"Lampu",
		"description":"LED",
		"tools":[{
			"name":"set_led",
			"description":"Atur LED",
			"input_schema":{"type":"object","$ref":"https://example.com/tool-schema"}
		}]
	}`
	if _, err := parseManifest([]byte(data), "kamar"); err == nil || !strings.Contains(err.Error(), "references must be local") {
		t.Fatalf("expected external reference rejection, got %v", err)
	}
}
