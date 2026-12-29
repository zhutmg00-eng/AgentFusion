// Spawns a grandchild process and then refuses to shut down, so the Go host can
// verify that the Windows job object recycles the whole tree. The grandchild
// pid is printed to stderr for the test.
import process from "node:process";
import { spawn } from "node:child_process";
import { run, writeFrame } from "./protocol_fixture.js";

run({
  onInit: () => {
    const child = spawn(process.execPath, ["-e", "setInterval(() => {}, 1000)"], {
      stdio: ["ignore", "ignore", "ignore"],
      windowsHide: true,
    });
    process.stderr.write(`grandchild_pid=${child.pid}\n`);
    writeFrame({
      type: "ready",
      protocol: 1,
      port: 47825,
      instanceId: "55555555-6666-4777-8888-999999999999",
      version: "0.0.0-fixture",
      pid: process.pid,
    });
  },
  onShutdown: () => {},
  onEof: () => {},
});

setInterval(() => {}, 1000);
