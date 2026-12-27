package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestMCP(t *testing.T) {
	var out bytes.Buffer
	input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"lumi_record","arguments":{"devices":"dev"}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"lumi_devices","arguments":{"hub":"https://example.com"}}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"lumi_pair"}}
`
	if serveMCP(context.Background(), strings.NewReader(input), &out) != 0 {
		t.Fatal("stdio error")
	}
	dec := json.NewDecoder(&out)
	for i := 1; i <= 5; i++ {
		var msg struct {
			ID     int
			Result struct {
				ProtocolVersion string
				Tools           []tool
			}
			Error struct{ Code int }
		}
		if err := dec.Decode(&msg); err != nil || msg.ID != i {
			t.Fatalf("id %d: %v", i, err)
		}
		switch i {
		case 1:
			if msg.Result.ProtocolVersion != "2025-06-18" {
				t.Fatal("negotiation")
			}
		case 2:
			if len(msg.Result.Tools) != 8 {
				t.Fatal("tool list")
			}
		default:
			if msg.Error.Code != -32602 {
				t.Errorf("bad call %d must fail before connecting", i)
			}
		}
	}
}
