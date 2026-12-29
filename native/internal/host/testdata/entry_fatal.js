// Startup failure fixture: fatal{listen_failed} + exit 1 after init.
import process from "node:process";
import { fatal, run } from "./protocol_fixture.js";

run({
  onInit: () => {
    process.stderr.write("fixture fatal: 端口被占用\n");
    fatal("listen_failed", "端口不可用", 1);
  },
});
