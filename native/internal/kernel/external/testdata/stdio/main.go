// Synthetic local driver used by both kernel and HTTP tests.
package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"time"
)

type M = map[string]any

func main() {
	if len(os.Args) > 1 && os.Args[1] == "child" {
		time.Sleep(30 * time.Second)
		return
	}
	if os.Getenv("FUSION_SYNTHETIC_SECRET") != "" {
		os.Exit(3)
	}
	// Spawn as soon as the image starts, before reading even the first byte.
	// The Windows job must already own this process.
	child := exec.Command(os.Args[0], "child")
	if child.Start() != nil {
		os.Exit(4)
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	ready := false
	for {
		var req M
		if in.Decode(&req) != nil {
			return
		}
		info := M{"pid": os.Getpid(), "child": child.Process.Pid, "script": len(os.Args) > 1}
		reply := M{"jsonrpc": "2.0", "id": req["id"]}
		switch req["method"] {
		case "initialize":
			reply["result"] = M{"protocolVersion": "2025-06-18", "capabilities": M{"tools": M{}}, "serverInfo": M{"name": "fixture", "version": "1"}}
		case "notifications/initialized":
			ready = true
			continue
		case "tools/call":
			params := req["params"].(M)
			if !ready || params["name"] != "echo" {
				os.Exit(5)
			}
			args := params["arguments"].(M)
			if args["wait"] == true {
				if os.WriteFile("waiting", []byte("1"), 0600) != nil {
					os.Exit(6)
				}
				time.Sleep(30 * time.Second)
			}
			if args["mismatch"] == true {
				reply["id"] = 9999
			}
			out.Encode(M{"jsonrpc": "2.0", "method": "notifications/message", "params": M{}})
			reply["result"] = M{"content": []any{M{"type": "text", "text": "fixture-result"}}, "structuredContent": info}
		default:
			if req["v"] != float64(1) {
				os.Exit(7)
			}
			info["value"] = "fixture-result"
			reply = M{"v": 1, "id": req["id"], "ok": true, "result": info}
		}
		if out.Encode(reply) != nil {
			return
		}
	}
}
