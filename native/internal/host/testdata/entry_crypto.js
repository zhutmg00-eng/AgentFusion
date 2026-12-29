// Credential-bridge fixture for the Go host tests (docs/DESKTOP_PROTOCOL.md §8).
//
// It behaves like the Node service on the crypto channel: after `ready` it sends
// a fixed script of `crypto_request` frames (round trip, several in flight,
// malformed ids/ops/base64 and an oversized payload) and echoes every
// `crypto_response` it gets back to stderr as `CRYPTO_RESPONSE <json>` so the
// Go test can assert on the host's answers. stdout stays pure NDJSON.
import process from "node:process";
import { stopped, writeFrame } from "./protocol_fixture.js";

const TOKEN_RE = /^[0-9a-f]{64}$/;
const MAX_CRYPTO_BYTES = 64 * 1024;
const PLAINTEXT = "agentfusion-凭据-roundtrip";

const b64 = (text) => Buffer.from(text, "utf8").toString("base64");

let initialized = false;
let sentDecryptFollowUp = false;
const seen = new Set();

function logRequest(message) {
  process.stderr.write(`${message}\n`);
}

function send(id, op, data) {
  logRequest(`CRYPTO_REQUEST id=${id} op=${op}`);
  writeFrame({ type: "crypto_request", id, op, data });
}

/** The script: one round trip, a concurrent batch and the invalid shapes. */
function sendScript() {
  /* 1: encrypt, 2: decrypt of whatever 1 returned (sent when the answer lands) */
  send(1, "encrypt", b64(PLAINTEXT));
  /* 3..5: three requests in flight at once */
  send(3, "encrypt", b64("concurrent-3"));
  send(4, "encrypt", b64("concurrent-4"));
  send(5, "encrypt", b64("concurrent-5"));
  /* 6: not base64 at all */
  send(6, "encrypt", "!!!not base64!!!");
  /* 7: decodes to one byte over the 64 KiB cap */
  send(7, "encrypt", Buffer.alloc(MAX_CRYPTO_BYTES + 1, 0x41).toString("base64"));
  /* 8: unknown op */
  send(8, "sign", b64("x"));
  /* 0: id must be positive */
  send(0, "encrypt", b64("x"));
}

/** 8 script ids (1, 3..8, 0) plus the follow-up decrypt with id 2. */
const EXPECTED_RESPONSES = 9;

function onCryptoResponse(frame) {
  if (seen.has(frame.id)) return;
  seen.add(frame.id);
  /* echo the answer for the Go assertions */
  process.stderr.write(`CRYPTO_RESPONSE ${JSON.stringify(frame)}\n`);

  if (frame.id === 1 && !sentDecryptFollowUp) {
    sentDecryptFollowUp = true;
    /* 2: feed the ciphertext straight back; the host must unprotect it */
    send(2, "decrypt", frame.ok === true && typeof frame.data === "string" ? frame.data : b64("fallback"));
  }
  if (seen.size >= EXPECTED_RESPONSES) {
    process.stderr.write("CRYPTO_DONE\n");
  }
}

function handleFrame(frame) {
  if (frame.type === "init") {
    if (initialized) return stopped(2);
    if (frame.protocol !== 1 || !TOKEN_RE.test(String(frame.token ?? ""))) return stopped(2);
    initialized = true;
    writeFrame({
      type: "ready",
      protocol: 1,
      port: 47822,
      instanceId: "22222222-3333-4444-8555-666666666666",
      version: "0.0.0-fixture",
      pid: process.pid,
    });
    sendScript();
    return;
  }
  if (frame.type === "shutdown") return stopped(0);
  if (frame.type === "crypto_response") return onCryptoResponse(frame);
  // Unknown frame types are ignored (protocol §2).
}

process.stdin.setEncoding("utf8");
let buffer = "";
process.stdin.on("data", (chunk) => {
  buffer += chunk;
  for (;;) {
    const idx = buffer.indexOf("\n");
    if (idx < 0) break;
    const line = buffer.slice(0, idx);
    buffer = buffer.slice(idx + 1);
    if (!line.trim()) continue;
    let frame;
    try {
      frame = JSON.parse(line);
    } catch {
      return stopped(2);
    }
    if (typeof frame?.type !== "string") return stopped(2);
    handleFrame(frame);
  }
});
process.stdin.on("end", () => stopped(initialized ? 0 : 2));
