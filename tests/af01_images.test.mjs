import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import http from "node:http";
import zlib from "node:zlib";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";
import { inspectImageBuffer, validateUserImages, MAX_USER_IMAGES } from "../src/harness/images.js";

/** Create a valid minimal PNG with a blue circle drawn on white background. */
function makeBlueCirclePng(width = 32, height = 32) {
  const signature = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  const crcTable = new Uint32Array(256);
  for (let n = 0; n < 256; n++) {
    let c = n;
    for (let k = 0; k < 8; k++) c = (c & 1) ? (0xedb88320 ^ (c >>> 1)) : (c >>> 1);
    crcTable[n] = c >>> 0;
  }
  const crc32 = (buf) => {
    let c = 0xffffffff;
    for (const b of buf) c = crcTable[(c ^ b) & 0xff] ^ (c >>> 8);
    return (c ^ 0xffffffff) >>> 0;
  };
  const chunk = (type, data) => {
    const typeBuf = Buffer.from(type, "ascii");
    const len = Buffer.alloc(4);
    len.writeUInt32BE(data.length, 0);
    const crcBuf = Buffer.alloc(4);
    crcBuf.writeUInt32BE(crc32(Buffer.concat([typeBuf, data])), 0);
    return Buffer.concat([len, typeBuf, data, crcBuf]);
  };

  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // bit depth
  ihdr[9] = 2; // RGB
  ihdr[10] = 0;
  ihdr[11] = 0;
  ihdr[12] = 0;

  // Raw scanlines (filter byte 0 + RGB pixels)
  const raw = Buffer.alloc(height * (1 + width * 3));
  const cx = width / 2;
  const cy = height / 2;
  const r = Math.min(width, height) * 0.35;
  for (let y = 0; y < height; y++) {
    const rowStart = y * (1 + width * 3);
    raw[rowStart] = 0;
    for (let x = 0; x < width; x++) {
      const dist = Math.hypot(x - cx, y - cy);
      const onRing = Math.abs(dist - r) < 2;
      const off = rowStart + 1 + x * 3;
      if (onRing) {
        raw[off] = 0;
        raw[off + 1] = 102;
        raw[off + 2] = 255; // blue ring
      } else {
        raw[off] = 255;
        raw[off + 1] = 255;
        raw[off + 2] = 255;
      }
    }
  }
  const idat = zlib.deflateSync(raw);
  return Buffer.concat([signature, chunk("IHDR", ihdr), chunk("IDAT", idat), chunk("IEND", Buffer.alloc(0))]);
}

/** Create a minimal valid JPEG header (SOI + APP0 + SOF0 + EOI) for dimension/magic testing. */
function makeMinimalJpeg(width = 64, height = 48) {
  const sof0 = Buffer.from([
    0xff, 0xc0, 0x00, 0x0b, 0x08,
    (height >> 8) & 0xff, height & 0xff,
    (width >> 8) & 0xff, width & 0xff,
    0x01, 0x01, 0x11, 0x00,
  ]);
  return Buffer.concat([Buffer.from([0xff, 0xd8]), sof0, Buffer.from([0xff, 0xd9])]);
}

/** Fake OpenAI-compatible gateway exposing one text-only model and one vision model. */
async function startMockGateway() {
  const capturedBodies = [];
  const srv = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const url = new URL(req.url, "http://127.0.0.1");
      if (req.method === "GET" && url.pathname === "/v1/models") {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({
          data: [
            { id: "mock/text-only", display_name: "Mock Text Only", modalities: { input: ["text"] }, context_length: 128000 },
            { id: "mock/vision-pro", display_name: "Mock Vision Pro", modalities: { input: ["text", "image"] }, context_length: 128000 },
          ],
        }));
        return;
      }
      if (req.method === "POST" && url.pathname === "/v1/chat/completions") {
        const body = JSON.parse(Buffer.concat(chunks).toString("utf8"));
        capturedBodies.push(body);
        res.writeHead(200, { "Content-Type": "text/event-stream; charset=utf-8" });
        const reply = "已收到你的截图，蓝圈标记的位置已经清楚。";
        const frame1 = {
          id: "chatcmpl-af01",
          object: "chat.completion.chunk",
          model: body.model,
          choices: [{ index: 0, delta: { role: "assistant", content: reply }, finish_reason: null }],
        };
        const frame2 = {
          id: "chatcmpl-af01",
          object: "chat.completion.chunk",
          model: body.model,
          choices: [{ index: 0, delta: {}, finish_reason: "stop" }],
          usage: { prompt_tokens: 120, completion_tokens: 20, total_tokens: 140 },
        };
        res.write(`data: ${JSON.stringify(frame1)}\n\n`);
        res.write(`data: ${JSON.stringify(frame2)}\n\n`);
        res.write("data: [DONE]\n\n");
        res.end();
        return;
      }
      res.writeHead(404);
      res.end("not found");
    });
  });
  await new Promise((resolve) => srv.listen(0, "127.0.0.1", resolve));
  const { port } = srv.address();
  return {
    url: `http://127.0.0.1:${port}/v1`,
    capturedBodies,
    close: () => new Promise((resolve) => srv.close(resolve)),
  };
}

function apiClient(server) {
  return async (path, method = "GET", body) => {
    const response = await fetch(server.url + path, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await response.json(); } catch { /* non-JSON */ }
    return { status: response.status, headers: response.headers, json, raw: response };
  };
}

test("AF01 unit: validates PNG/JPEG headers and rejects decompression bombs, oversized or invalid formats", () => {
  const png = makeBlueCirclePng(40, 30);
  const infoPng = inspectImageBuffer(png);
  assert.equal(infoPng.mimeType, "image/png");
  assert.equal(infoPng.width, 40);
  assert.equal(infoPng.height, 30);

  const jpg = makeMinimalJpeg(320, 240);
  const infoJpg = inspectImageBuffer(jpg);
  assert.equal(infoJpg.mimeType, "image/jpeg");
  assert.equal(infoJpg.width, 320);
  assert.equal(infoJpg.height, 240);

  // Decompression bomb PNG header (6000x6000 = 36M > 25M pixels)
  const bomb = Buffer.from(png);
  bomb.writeUInt32BE(6000, 16);
  bomb.writeUInt32BE(6000, 20);
  assert.throws(() => inspectImageBuffer(bomb), (err) => err.status === 413 && err.code === "IMAGE_PIXELS_TOO_LARGE");

  // Non-PNG/JPEG (e.g. GIF disguised as .png)
  const gif = Buffer.from("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9");
  assert.throws(() => validateUserImages([{ name: "fake.png", data_base64: gif.toString("base64") }]),
    (err) => err.status === 400 && err.code === "UNSUPPORTED_IMAGE_FORMAT");

  // Too many images
  const tooMany = Array.from({ length: MAX_USER_IMAGES + 1 }, (_, i) => ({
    name: `img-${i}.png`,
    data_base64: png.toString("base64"),
  }));
  assert.throws(() => validateUserImages(tooMany), (err) => err.status === 400 && err.code === "TOO_MANY_IMAGES");
});

test("AF01 e2e: blue-circle PNG reaches vision model, persists across restart, and text-only model requires explicit choice", async (t) => {
  const gateway = await startMockGateway();
  t.after(() => gateway.close());

  const server = await startServer({
    host: "127.0.0.1",
    port: 0,
    skipGateway: true,
  });
  t.after(() => server.close());
  const httpClient = apiClient(server);

  // Point the server at our local mock gateway via settings API
  const setGw = await httpClient("/api/settings", "PUT", {
    provider: "custom",
    gateway_url: gateway.url,
    model: "mock/text-only",
  });
  assert.equal(setGw.status, 200);
  await httpClient("/api/models?refresh=1");

  // Verify model catalog exposes input modalities
  const modelsRes = await httpClient("/api/models");
  assert.equal(modelsRes.status, 200);
  const byId = Object.fromEntries(modelsRes.json.data.map((m) => [m.id, m]));
  assert.deepEqual(byId["mock/text-only"].input, ["text"]);
  assert.ok(byId["mock/vision-pro"].input.includes("image"));

  const pngBuf = makeBlueCirclePng(36, 28);
  const pngB64 = pngBuf.toString("base64");

  // 1) Text-only default model must block with 409 VISION_MODEL_REQUIRED without creating a session
  const blocked = await httpClient("/api/sessions", "POST", {
    prompt: "请看这个蓝圈按钮的位置",
    images: [{ name: "blue-circle.png", mime_type: "image/png", data_base64: pngB64 }],
  });
  assert.equal(blocked.status, 409);
  assert.equal(blocked.json.code, "VISION_MODEL_REQUIRED");
  assert.equal(blocked.json.model, "mock/text-only");
  assert.ok(blocked.json.vision_models.some((m) => m.id === "mock/vision-pro"));
  const sessionsAfterBlock = await httpClient("/api/sessions");
  assert.equal(sessionsAfterBlock.json.sessions.length, 0, "blocked request must not leave an orphan session");

  // 2) User explicitly chooses strip_images on text-only model -> succeeds without sending image
  const stripped = await httpClient("/api/sessions", "POST", {
    prompt: "纯文字说明即可",
    images: [{ name: "blue-circle.png", mime_type: "image/png", data_base64: pngB64 }],
    image_policy: "strip_images",
  });
  assert.equal(stripped.status, 201);
  await server.app.harness.get(stripped.json.session_id).waitForIdle();
  assert.equal(gateway.capturedBodies.length, 1);
  const strippedUserMsg = gateway.capturedBodies[0].messages.find((m) => m.role === "user");
  assert.equal(typeof strippedUserMsg.content, "string");

  // 3) User switches to vision model and sends blue-circle PNG + text -> vision model request contains the exact image
  const created = await httpClient("/api/sessions", "POST", {
    prompt: "请看蓝圈里的按钮",
    model: "mock/vision-pro",
    images: [{ name: "blue-circle.png", mime_type: "image/png", data_base64: pngB64 }],
  });
  assert.equal(created.status, 201);
  const sid = created.json.session_id;
  await server.app.harness.get(sid).waitForIdle();

  assert.equal(gateway.capturedBodies.length, 2);
  const visionReq = gateway.capturedBodies[1];
  assert.equal(visionReq.model, "mock/vision-pro");
  const userTurn = visionReq.messages.find((m) => m.role === "user");
  assert.ok(Array.isArray(userTurn.content), "vision request user content must be multimodal array");
  const imgPart = userTurn.content.find((p) => p.type === "image_url");
  assert.ok(imgPart, "vision request must include image_url block");
  assert.equal(imgPart.image_url.url, `data:image/png;base64,${pngB64}`);

  // 4) Persisted metadata & raw file download work
  const snap = await httpClient(`/api/sessions/${sid}`);
  assert.equal(snap.status, 200);
  const userMsg = snap.json.messages.find((m) => m.speaker === "user");
  assert.equal(userMsg.meta.images.length, 1);
  const fileId = userMsg.meta.images[0].file_id;
  assert.equal(userMsg.meta.images[0].width, 36);
  assert.equal(userMsg.meta.images[0].height, 28);
  assert.equal(userMsg.meta.images[0].mime_type, "image/png");

  const rawResp = await fetch(`${server.url}/api/sessions/${sid}/artifacts/${fileId}/raw`);
  assert.equal(rawResp.status, 200);
  assert.equal(rawResp.headers.get("content-type"), "image/png");
  const downloaded = Buffer.from(await rawResp.arrayBuffer());
  assert.ok(downloaded.equals(pngBuf), "persisted raw image bytes must match uploaded PNG");

  // 5) Follow-up message with JPEG on the same vision session
  const jpgBuf = makeMinimalJpeg(80, 60);
  const followup = await httpClient(`/api/sessions/${sid}/messages`, "POST", {
    content: "再看这张补充截图",
    images: [{ name: "detail.jpg", mime_type: "image/jpeg", data_base64: jpgBuf.toString("base64") }],
  });
  assert.equal(followup.status, 202);
  await server.app.harness.get(sid).waitForIdle();
  assert.equal(gateway.capturedBodies.length, 3);
  const followupReq = gateway.capturedBodies[2];
  const lastUser = [...followupReq.messages].reverse().find((m) => m.role === "user");
  assert.ok(lastUser.content.some((p) => p.type === "image_url" && p.image_url.url.startsWith("data:image/jpeg;base64,")));

  // 6) Restart server and verify image attachments remain replayable!
  await server.close();
  const restarted = await startServer({
    host: "127.0.0.1",
    port: 0,
    skipGateway: false,
  });
  t.after(() => restarted.close());
  const http2 = apiClient(restarted);
  const restoredSnap = await http2(`/api/sessions/${sid}`);
  assert.equal(restoredSnap.status, 200);
  const restoredUsers = restoredSnap.json.messages.filter((m) => m.speaker === "user");
  assert.equal(restoredUsers.length, 2);
  assert.equal(restoredUsers[0].meta.images[0].file_id, fileId);
  assert.equal(restoredUsers[1].meta.images[0].mime_type, "image/jpeg");

  const rawAfterRestart = await fetch(`${restarted.url}/api/sessions/${sid}/artifacts/${fileId}/raw`);
  assert.equal(rawAfterRestart.status, 200);
  assert.ok(Buffer.from(await rawAfterRestart.arrayBuffer()).equals(pngBuf));
});
