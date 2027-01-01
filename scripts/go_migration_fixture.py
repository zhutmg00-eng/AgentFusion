"""Independent, no-dependency loopback model fixture for the isolated Go pilot.

Run from a console, then copy the *printed* endpoint into the candidate EXE's
--pilot-endpoint argument. This fixture never calls an external service, executes
a tool, logs inputs or writes chat data. Close with Ctrl-C.
"""
import argparse
import http.client
import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

REPLY = "合成模型已收到你的试用消息；没有调用外部模型或工具。"
MODEL = "pilot-chat"


def json_bytes(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode("utf-8")


def events(protocol):
    def line(event):
        return b"data: " + json_bytes(event) + b"\n\n"

    if protocol == "/v1/chat/completions":
        return line({"choices": [{"index": 0, "delta": {"content": REPLY}, "finish_reason": "stop"}]}) + b"data: [DONE]\n\n"
    if protocol == "/v1/responses":
        msg = {"id": "demo", "type": "message", "role": "assistant", "status": "completed",
               "content": [{"type": "output_text", "text": REPLY}]}
        return line({"type": "response.output_text.delta", "item_id": "demo", "output_index": 0, "content_index": 0, "delta": REPLY}) + line(
            {"type": "response.completed", "response": {"status": "completed", "output": [msg]}})
    if protocol == "/v1/messages":
        return b"".join(map(line, [
            {"type": "message_start", "message": {"id": "demo", "role": "assistant", "content": []}},
            {"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}},
            {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": REPLY}},
            {"type": "content_block_stop", "index": 0},
            {"type": "message_delta", "delta": {"stop_reason": "end_turn"}},
            {"type": "message_stop"},
        ]))
    raise ValueError("unsupported protocol")


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *unused):
        pass  # Never log conversation or request headers.

    def scope_ok(self):
        return self.headers.get("Host") == "127.0.0.1:" + str(self.server.server_port) and not self.headers.get("Origin")

    def answer(self, status, data=b"", content_type="application/json"):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        if status == 200 and self.path == "/v1/models":
            self.send_header("X-AgentFusion-Pilot-Fixture", "1")
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if not self.scope_ok():
            return self.answer(403)
        if self.path != "/v1/models":
            return self.answer(404)
        return self.answer(200, json_bytes({"data": [{"id": MODEL}]}))

    def do_POST(self):
        if not self.scope_ok():
            return self.answer(403)
        if self.path not in ("/v1/chat/completions", "/v1/responses", "/v1/messages"):
            return self.answer(404)
        if self.headers.get("Transfer-Encoding"):
            return self.answer(400)
        try:
            size = int(self.headers["Content-Length"])
        except (ValueError, TypeError):
            return self.answer(400)
        if not 0 < size <= 2 << 20:
            return self.answer(413)
        self.connection.settimeout(5)
        try:
            body = json.loads(self.rfile.read(size))
        except (ValueError, OSError):
            return self.answer(400)
        if not isinstance(body, dict) or body.get("model") != MODEL:
            return self.answer(400)
        return self.answer(200, events(self.path), "text/event-stream; charset=utf-8")


def verify(server):
    def call(method, path, body=None, headers=None):
        c = http.client.HTTPConnection("127.0.0.1", server.server_port, timeout=3)
        try:
            c.request(method, path, body=body, headers=headers or {})
            r = c.getresponse()
            return r.status, r.getheader("X-AgentFusion-Pilot-Fixture"), r.read()
        finally:
            c.close()

    status, marker, raw = call("GET", "/v1/models")
    assert (status, marker, json.loads(raw)) == (200, "1", {"data": [{"id": MODEL}]})
    for path in ("/v1/chat/completions", "/v1/responses", "/v1/messages"):
        status, _, raw = call("POST", path, json_bytes({"model": MODEL}))
        assert status == 200 and REPLY.encode() in raw and raw.count(b"data: ") >= 2
    assert call("POST", "/v1/chat/completions", b'{"model":"not-pilot"}')[0] == 400
    assert call("GET", "/v1/models", headers={"Origin": "https://example.invalid"})[0] == 403
    assert call("GET", "/v1/models", headers={"Host": "not-local.invalid"})[0] == 403
    assert call("GET", "/not-a-model")[0] == 404


if __name__ == "__main__":
    args = argparse.ArgumentParser(description=__doc__)
    args.add_argument("--self-test", action="store_true")
    opts = args.parse_args()
    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as srv:
        if opts.self_test:
            worker = threading.Thread(target=srv.serve_forever, daemon=True)
            worker.start()
            try:
                verify(srv)
                print("fixture self-test OK (local only; no model credentials)")
            finally:
                srv.shutdown()
                worker.join()
        else:
            print("Synthetic pilot endpoint: http://127.0.0.1:%d/v1" % srv.server_port, flush=True)
            print("Keep this window open. Ctrl-C stops just this fixture.", flush=True)
            try:
                srv.serve_forever()
            except KeyboardInterrupt:
                pass
