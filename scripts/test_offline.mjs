// Keep all original product and migration assertions. The SQLite wall-clock
// contract (<1 ms, unchanged) must not compete with dozens of unrelated Node
// workers. npm run test:parallel preserves the original saturated diagnostic.
import { globSync } from "node:fs";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../", import.meta.url));
const files = globSync("tests/**/*.test.mjs", { cwd: root }).map(p => p.replaceAll("\\", "/")).sort();
const bench = "tests/kernel_store_bench.test.mjs";
if (files.filter(f => f === bench).length !== 1 || files.length < 2 || new Set(files).size !== files.length) {
  throw new Error("offline test inventory invalid");
}
const groups = [
  { title: "product and migration", jobs: 4, paths: files.filter(f => f !== bench) },
  { title: "isolated SQLite benchmark", jobs: 1, paths: [bench] }
];
const extra = process.argv.slice(2);
for (const group of groups) {
  console.log("[offline] " + group.title + ": " + group.paths.length + " files; file concurrency " + group.jobs);
  const child = spawnSync(process.execPath,
    ["--test", "--test-concurrency=" + group.jobs, ...extra, ...group.paths],
    { cwd: root, stdio: "inherit", windowsHide: true });
  if (child.error) throw child.error;
  if (child.status !== 0) process.exitCode = child.status ?? 1;
}
