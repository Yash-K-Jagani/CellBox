package main

import (
	"encoding/json"
	"testing"
)

func TestBuildMCPConfigJSON(t *testing.T) {
	raw, err := buildMCPConfigJSON("/usr/local/bin/cellbox", "os")
	if err != nil {
		t.Fatalf("buildMCPConfigJSON failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	servers := parsed["mcpServers"].(map[string]any)
	cb := servers["cellbox"].(map[string]any)
	if cb["command"] != "/usr/local/bin/cellbox" {
		t.Fatalf("unexpected command: %v", cb["command"])
	}
}
