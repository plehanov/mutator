package adapters

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIInitValidateSubmit(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "--workspace", dir},
		{"validate", "--workspace", dir, "--group", "smoke", "--batch", "one"},
		{"submit", "--workspace", dir, "--group", "smoke", "--batch", "one"},
	} {
		var out bytes.Buffer
		if err := CLI(args, &out); err != nil {
			t.Fatal(args, err, out.String())
		}
	}
	if err := CLI([]string{"submit", "--workspace", dir}, &bytes.Buffer{}); err == nil {
		t.Fatal("empty selection accepted")
	}
	if err := CLI([]string{"submit", "--workspace", dir, "--group", "smoke", "--batch", "one"}, &bytes.Buffer{}); err == nil {
		t.Fatal("duplicate batch accepted")
	}
	if !strings.HasSuffix(filepath.Join(dir, "out"), "/out") {
		t.Fatal("bad path")
	}
}

func TestMCPProtocolAndToolList(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"mutator_status","arguments":{"workspace":"relative"}}}`,
		`{not json}`,
	}, "\n")
	var out bytes.Buffer
	if err := serveMCP(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatal(out.String())
	}
	for _, line := range lines {
		var reply map[string]any
		if err := json.Unmarshal([]byte(line), &reply); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(lines[1], "mutator_heuristics") || !strings.Contains(lines[1], "mutator_logs") {
		t.Fatal(lines[1])
	}
	if !strings.Contains(lines[2], `"isError":true`) {
		t.Fatal(lines[2])
	}
}
