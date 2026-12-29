// Happy path fixture: init -> ready -> shutdown/EOF -> stopped -> exit 0.
import process from "node:process";
import { dataRootArgv, run, stopped, writeFrame } from "./protocol_fixture.js";

process.stderr.write(`fixture ok: data-root=${dataRootArgv()}\n`);

run({
  onInit: () => {
    writeFrame({
      type: "ready",
      protocol: 1,
      port: 47821,
      instanceId: "11111111-2222-4333-8444-555555555555",
      version: "0.0.0-fixture",
      pid: process.pid,
    });
  },
  onShutdown: () => stopped(0),
});
