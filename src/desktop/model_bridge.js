// Private desktop control pipe. Only the host negotiates the transport.
// No provider payload goes into the public API, diagnostics or the filesystem.
const CHUNK = 384 * 1024;
const MAX_REQUEST = 64 * 1024 * 1024;
const MAX_EVENT = 32 * 1024 * 1024;
const LIMIT = 16;

function failure(message = "桌面模型传输中断，请核对请求状态后再试。") {
  return { type: "error", message, retryable: false };
}
function aborted() {
  return { type: "error", code: "aborted", message: "aborted", retryable: false };
}

export function createModelBridge(send) {
  let serial = 0;
  let closed = false;
  const calls = new Map();
  // Encoding can fail synchronously, even if the pipe normally returns a promise.
  const write = async (frame) => send(frame);

  function handleFrame(frame) {
    if (frame.type !== "model_event") return false;
    const call = calls.get(frame.id);
    if (!call || call.ended) return true;
    try {
      if (frame.part !== call.parts.length || typeof frame.more !== "boolean" ||
          typeof frame.data !== "string" || !frame.data.length) throw Error();
      const bytes = Buffer.from(frame.data, "base64");
      call.size += bytes.length;
      if (!bytes.length || call.size > MAX_EVENT) throw Error();
      call.parts.push(bytes);
      if (!frame.more) {
        const event = JSON.parse(Buffer.concat(call.parts, call.size).toString("utf8"));
        call.parts = [];
        call.size = 0;
        if (typeof event?.type !== "string") throw Error();
        call.ended = event.type === "finish" || event.type === "error";
        call.pending.resolve(event);
      }
    } catch {
      call.stop(failure());
    }
    return true;
  }

  async function* stream({ model, request, apiKey, signal }) {
    if (closed || signal?.aborted) return yield aborted();
    if (calls.size >= LIMIT) return yield failure("同时进行的模型请求过多。");
    const id = ++serial;
    const call = {
      parts: [], size: 0, ended: false, pending: Promise.withResolvers(),
      stop(event) {
        if (call.ended) return;
        call.ended = true;
        call.pending.resolve(event);
        if (!closed) void write({ type: "model_cancel", id }).catch(() => {});
      },
    };
    calls.set(id, call);
    const cancel = () => call.stop(aborted());
    signal?.addEventListener("abort", cancel, { once: true });
    try {
      const wire = Buffer.from(JSON.stringify({ model, apiKey, request: { ...request, signal: undefined } }));
      if (wire.length > MAX_REQUEST) return yield failure("模型请求超过 64 MiB。");
      for (let offset = 0; offset < wire.length && !call.ended; offset += CHUNK) {
        await write({ type: "model_request", id, part: offset / CHUNK, more: offset + CHUNK < wire.length,
          data: wire.subarray(offset, offset + CHUNK).toString("base64") });
      }
      for (;;) {
        const event = await call.pending.promise;
        if (signal?.aborted || closed) return yield aborted();
        if (call.ended) return yield event;
        call.pending = Promise.withResolvers();
        yield event;
        if (!call.ended) await write({ type: "model_pull", id });
      }
    } catch {
      yield failure();
    } finally {
      cancel();
      signal?.removeEventListener("abort", cancel);
      calls.delete(id);
    }
  }

  return {
    stream, handleFrame,
    close() {
      closed = true;
      for (const call of calls.values()) call.stop(aborted());
      calls.clear();
    },
  };
}
