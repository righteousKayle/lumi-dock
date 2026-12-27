package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
)

// Each tool is mapped to a fixed CLI verb. Paths, pairing credentials and
// connection options cannot be supplied by the caller.
type tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema object `json:"inputSchema"`
}

func toolset() []tool {
	var list []tool
	add := func(name, desc, required, optional string) {
		props := object{}
		for _, k := range strings.Fields(required + " " + optional) {
			props[k] = object{"type": "string", "minLength": 1}
		}
		list = append(list, tool{"lumi_" + name, desc, object{"type": "object", "properties": props, "required": append([]string{}, strings.Fields(required)...), "additionalProperties": false}})
	}
	add("devices", "列出设备、画面与授权", "", "")
	add("targets", "查看归档位置与可用性", "", "")
	add("sessions", "列出录制会话", "", "")
	add("status", "按会话 ID 查询录制、标记和归档", "session", "")
	add("record", "录制指定设备的主屏。devices 为逗号分隔的 ID 或设备名，duration 如 30s、10m，必须指定", "devices duration", "name target")
	add("mark", "对指定会话打点", "session label", "note track-id")
	add("stop", "停止指定会话，可限定一个轨道", "session", "track-id")
	add("wait", "等待会话归档，timeout 如 30s", "session", "timeout")
	return list
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		Name            string            `json:"name"`
		Arguments       map[string]string `json:"arguments"`
		ProtocolVersion string            `json:"protocolVersion"`
	} `json:"params"`
}

func serveMCP(ctx context.Context, in io.Reader, out io.Writer) int {
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 1<<20)
	enc := json.NewEncoder(out)
	for sc.Scan() {
		var r rpcRequest
		err := json.Unmarshal(sc.Bytes(), &r)
		if err == nil && len(r.ID) == 0 {
			continue
		}
		resp := object{"jsonrpc": "2.0", "id": r.ID}
		fail := func(n int, msg string) { resp["error"] = object{"code": n, "message": msg} }
		switch {
		case !json.Valid(sc.Bytes()):
			fail(-32700, "Parse error")
		case err != nil:
			fail(-32602, "Invalid parameters")
		case r.JSONRPC != "2.0":
			fail(-32600, "Invalid Request")
		case r.Method == "initialize":
			version := r.Params.ProtocolVersion
			switch version {
			case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
			default:
				version = "2025-11-25"
			}
			resp["result"] = object{"protocolVersion": version, "capabilities": object{"tools": object{}}, "serverInfo": object{"name": "lumi-dock", "version": "0.2.0"}}
		case r.Method == "ping":
			resp["result"] = object{}
		case r.Method == "tools/list":
			resp["result"] = object{"tools": toolset()}
		case r.Method == "tools/call":
			result := callTool(ctx, r)
			if result == nil {
				fail(-32602, "Unknown tool or invalid arguments")
			} else {
				resp["result"] = result
			}
		default:
			fail(-32601, "Method not found")
		}
		if enc.Encode(resp) != nil {
			return 1
		}
	}
	if sc.Err() != nil {
		return 1
	}
	return 0
}
func callTool(ctx context.Context, r rpcRequest) object {
	for _, tool := range toolset() {
		if r.Params.Name != tool.Name {
			continue
		}
		argv := []string{strings.TrimPrefix(tool.Name, "lumi_")}
		for _, key := range tool.InputSchema["required"].([]string) {
			if strings.TrimSpace(r.Params.Arguments[key]) == "" {
				return nil
			}
		}
		for key, value := range r.Params.Arguments {
			if tool.InputSchema["properties"].(object)[key] == nil || value == "" {
				return nil
			}
			argv = append(argv, "--"+key+"="+value)
		}
		var stdout, stderr bytes.Buffer
		exit := run(ctx, argv, strings.NewReader(""), &stdout, &stderr)
		var content []object
		for _, b := range []*bytes.Buffer{&stdout, &stderr} {
			if b.Len() > 0 {
				content = append(content, object{"type": "text", "text": strings.TrimSpace(b.String())})
			}
		}
		return object{"content": content, "isError": exit != 0}
	}
	return nil
}
