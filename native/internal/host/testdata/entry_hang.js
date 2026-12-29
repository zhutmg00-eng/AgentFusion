// Never answers init (simulates a wedged child): the host must time out.
import process from "node:process";
import { run } from "./protocol_fixture.js";

run({
  onInit: () => {
    process.stderr.write("fixture hang: 不发送 ready\n");
  },
  onShutdown: () => {},
  onEof: () => {},
});

// Keep the event loop alive even if stdin closes.
setInterval(() => {}, 1000);
