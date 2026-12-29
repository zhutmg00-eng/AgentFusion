// Ignores the shutdown frame and only reacts to stdin EOF (protocol §2:
// EOF is equivalent to shutdown), exercising the EOF fallback path.
import process from "node:process";
import { run, stopped, writeFrame } from "./protocol_fixture.js";

run({
  onInit: () => {
    writeFrame({
      type: "ready",
      protocol: 1,
      port: 47823,
      instanceId: "33333333-4444-4555-8666-777777777777",
      version: "0.0.0-fixture",
      pid: process.pid,
    });
  },
  onShutdown: () => {
    process.stderr.write("fixture eof-only: 忽略 shutdown 帧\n");
  },
  onEof: () => stopped(0),
});
