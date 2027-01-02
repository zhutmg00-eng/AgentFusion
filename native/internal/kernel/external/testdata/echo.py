"""Minimal AgentFusion v1 script fixture, using only the Python standard library."""
import json
import os
import sys

for raw in sys.stdin.buffer:
    request = json.loads(raw)
    approved = request["v"] == 1 and request["name"] == "plugin__example__echo"
    if not approved or os.getenv("FUSION_SYNTHETIC_SECRET"):
        sys.exit(2)
    reply = {"v": 1, "ok": True, "id": request["id"], "result": request["args"]["text"]}
    print(json.dumps(reply), flush=True)
