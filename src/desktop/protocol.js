/**
 * Desktop control-protocol primitives — the Node side of
 * [docs/DESKTOP_PROTOCOL.md](../../docs/DESKTOP_PROTOCOL.md) v1.
 *
 * Kept dependency-free (node builtins only, no private internals) so both
 * `src/desktop/entry.js` and `src/api/server.js` (bearer-token comparison) can
 * import it and `tests/desktop_protocol.test.mjs` can unit-test it.
 */

import crypto from "node:crypto";

/** Control-protocol version carried by `init` / `ready`. */
export const PROTOCOL_VERSION = 1;

/** Host → Node NDJSON frame cap (64 KiB per line, §1). */
export const MAX_INBOUND_FRAME_BYTES = 64 * 1024;

/** Node → host NDJSON frame cap (1 MiB per line, §1). */
export const MAX_OUTBOUND_FRAME_BYTES = 1024 * 1024;

/** 32 CSPRNG bytes, lower-case hex (64 chars). */
export const TOKEN_PATTERN = /^[0-9a-f]{64}$/;

const NEWLINE = 0x0a;

/** True when `value` is a well-formed access token. */
export function isValidToken(value) {
  return typeof value === "string" && TOKEN_PATTERN.test(value);
}

/**
 * Constant-time token comparison. Equal-length buffers only — callers must not
 * learn the token length from timing (it is fixed at 64 chars anyway).
 */
export function tokensMatch(expected, provided) {
  if (!isValidToken(expected) || typeof provided !== "string") return false;
  const a = Buffer.from(expected, "utf8");
  const b = Buffer.from(provided, "utf8");
  if (a.length !== b.length) return false;
  return crypto.timingSafeEqual(a, b);
}

/** Extract the token from an `Authorization: Bearer <token>` header value. */
export function bearerToken(headerValue) {
  if (typeof headerValue !== "string") return null;
  const match = /^Bearer[ \t]+(\S+)$/i.exec(headerValue.trim());
  return match ? match[1] : null;
}

/** Serialize one control frame as an NDJSON line (Buffer, `\n` terminated). */
export function encodeFrame(frame, { maxBytes = MAX_OUTBOUND_FRAME_BYTES } = {}) {
  const payload = Buffer.from(`${JSON.stringify(frame)}\n`, "utf8");
  if (payload.length > maxBytes) {
    throw new Error(`outbound frame exceeds ${maxBytes} bytes`);
  }
  return payload;
}

/**
 * NDJSON frame writer for the `stdout` control channel.
 *
 * `write()` resolves once the frame has been handed to the stream so callers can
 * flush a terminal frame before `process.exit()`. Writes are chained, so
 * concurrent callers (the credential bridge answering crypto requests while a
 * `stopped` frame is on its way out) never race on the control channel and
 * frames always leave in call order.
 */
export function createFrameWriter(stream, { maxBytes = MAX_OUTBOUND_FRAME_BYTES, capture = true } = {}) {
  const sent = [];
  let chain = Promise.resolve();
  return {
    /** Frames written so far (diagnostics only). */
    sent,
    write(frame) {
      // encodeFrame throws synchronously on an oversized frame, exactly as before.
      const payload = encodeFrame(frame, { maxBytes });
      if (capture) sent.push(frame);
      const done = chain.then(
        () =>
          new Promise((resolve, reject) => {
            let settled = false;
            const settle = (err) => {
              if (settled) return;
              settled = true;
              if (err) reject(err);
              else resolve();
            };
            try {
              stream.write(payload, (err) => settle(err || null));
            } catch (err) {
              settle(err);
            }
          }),
      );
      // Keep the chain alive even when one frame fails to write.
      chain = done.then(
        () => {},
        () => {},
      );
      return done;
    },
  };
}

/**
 * Incremental line framer for the inbound (`stdin`) control channel.
 *
 * Handles frames split across chunks, `\r\n` endings, blank lines and the
 * 64 KiB per-frame cap. Frames are parsed as JSON objects; anything else is
 * reported through `onError({ code, message })` (the caller turns that into a
 * `fatal{code:"protocol_error"}`). After an error the framer stops emitting.
 *
 * @param {{ maxFrameBytes?: number, onFrame?: (frame: object) => void,
 *           onError?: (error: { code: string, message: string }) => void }} [options]
 */
export function createInboundFramer({
  maxFrameBytes = MAX_INBOUND_FRAME_BYTES,
  onFrame = null,
  onError = null,
} = {}) {
  let pending = Buffer.alloc(0);
  let failed = false;

  const fail = (message) => {
    if (failed) return;
    failed = true;
    pending = Buffer.alloc(0);
    onError?.({ code: "protocol_error", message });
  };

  const handleLine = (lineBuffer) => {
    if (lineBuffer.length > maxFrameBytes) {
      fail(`inbound frame exceeds ${maxFrameBytes} bytes`);
      return;
    }
    let text = lineBuffer.toString("utf8");
    if (text.endsWith("\r")) text = text.slice(0, -1);
    if (!text.trim()) return; // blank keepalive line
    let frame;
    try {
      frame = JSON.parse(text);
    } catch {
      fail("inbound frame is not valid JSON");
      return;
    }
    if (!frame || typeof frame !== "object" || Array.isArray(frame)) {
      fail("inbound frame must be a JSON object");
      return;
    }
    onFrame?.(frame);
  };

  return {
    /** Feed a chunk of the inbound stream (Buffer or string). */
    push(chunk) {
      if (failed) return;
      const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(String(chunk ?? ""), "utf8");
      if (buf.length === 0) return;
      pending = pending.length ? Buffer.concat([pending, buf]) : buf;
      let index = pending.indexOf(NEWLINE);
      while (index !== -1) {
        const line = pending.subarray(0, index);
        pending = pending.subarray(index + 1);
        handleLine(line);
        if (failed) return;
        index = pending.indexOf(NEWLINE);
      }
      // A line that never ends within the cap is a protocol error straight away.
      if (pending.length > maxFrameBytes) fail(`inbound frame exceeds ${maxFrameBytes} bytes`);
    },
    /** True once a protocol error has been reported. */
    get failed() {
      return failed;
    },
  };
}
