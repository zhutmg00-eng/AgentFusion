// Drive the production Node transport over real pipes without a database.
import { createFrameWriter, createInboundFramer } from "../../../../src/desktop/protocol.js";
import { createModelBridge } from "../../../../src/desktop/model_bridge.js";
import { createEngineTransportAdapter } from "../../../../src/kernel/model/engine_transport.js";
import { stopped } from "./protocol_fixture.js";

const writer = createFrameWriter(process.stdout, { capture: false });
const bridge = createModelBridge(writer.write);
async function exercise(api) {
  const model = { id: api, api, baseUrl: process.env.FUSION_GATEWAY };
  const adapter = createEngineTransportAdapter({
    modelBridge: bridge, resolveModel: () => model, getApiKey: () => "test-secret",
    getFetchImpl: () => () => { throw Error("unexpected Node fetch"); },
  });
  const events = [];
  const messages = [{ role: "user", content: "合成".repeat(80000) }];
  for await (const ev of adapter.stream({ modelId: api, messages })) events.push(ev);
  const last = events.at(-1);
  if (last?.type !== "finish" || !JSON.stringify(last.message).includes("流".repeat(20000))) {
    throw Error(api + " failed");
  }
}
const framer = createInboundFramer({
  onFrame(frame) {
    if (frame.type !== "init") return bridge.handleFrame(frame);
    if (frame.modelTransport !== "go-v1") return stopped(1);
    void writer.write({ type: "ready", protocol: 1, port: 47821, instanceId: "test",
      modelTransport: frame.modelTransport, pid: process.pid });
    Promise.all(["openai-completions", "openai-responses", "anthropic-messages"].map(exercise))
      .then(() => stopped(), err => { process.stderr.write(err.message); stopped(1); });
  },
  onError() { stopped(1); },
});
process.stdin.on("data", chunk => framer.push(chunk));
