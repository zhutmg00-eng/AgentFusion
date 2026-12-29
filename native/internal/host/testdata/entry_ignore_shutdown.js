// Answers init with ready but then ignores shutdown and stdin EOF: the host has
// to give up after its shutdown timeout and kill the process tree.
import process from "node:process";
import { run, writeFrame } from "./protocol_fixture.js";

run({
  onInit: () => {
    writeFrame({
      type: "ready",
      protocol: 1,
      port: 47822,
      instanceId: "22222222-3333-4444-8555-666666666666",
      version: "0.0.0-fixture",
      pid: process.pid,
    });
    process.stderr.write("fixture ignore-shutdown\n");
  },
  onShutdown: () => {},
  onEof: () => {},
});

setInterval(() => {}, 1000);
