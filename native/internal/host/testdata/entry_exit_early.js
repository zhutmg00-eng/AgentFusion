// Dies before sending any frame (simulates a broken node bootstrap).
import process from "node:process";

process.stderr.write("fixture exit-early: 启动失败\n");
process.exit(3);
