// Rejects the init frame: fatal{bad_init} + exit 2, no ready.
import { run } from "./protocol_fixture.js";

run({ rejectInit: true });
