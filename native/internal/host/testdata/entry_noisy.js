// Writes a lot of stderr and deliberately echoes the access token into it, so
// the Go host can be checked for the bounded tail and for token redaction.
import process from "node:process";
import { run, stopped, writeFrame } from "./protocol_fixture.js";

run({
  onInit: (frame) => {
    for (let i = 0; i < 400; i += 1) {
      process.stderr.write(`fixture noisy 日志行 ${i} ${"x".repeat(80)}\n`);
    }
    process.stderr.write(`leaked-token=${frame.token}\n`);
    process.stderr.write("SPAM-END\n");
    writeFrame({
      type: "ready",
      protocol: 1,
      port: 47824,
      instanceId: "44444444-5555-4666-8777-888888888888",
      version: "0.0.0-fixture",
      pid: process.pid,
    });
  },
  onShutdown: () => stopped(0),
});
