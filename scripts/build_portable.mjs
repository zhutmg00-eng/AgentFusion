// Windows x64 portable app. The Go host resolves its private Node runtime and
// src/desktop/entry.js relative to the executable, including after relocation.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { assertNotC } from "../src/cdrive_guard.js";

const root = fs.realpathSync(fileURLToPath(new URL("../", import.meta.url)));
const dist = assertNotC(path.join(root, "dist"), "portable build");
const output = path.join(dist, "AgentFusion-win64");
const read = name => JSON.parse(fs.readFileSync(path.join(root, name), "utf8"));
const { name, version, type, dependencies, engines, fusion } = read("package.json");
const lock = read("package-lock.json");
if (read("native/mygo.json").version !== version) throw Error("Go 与 Node 版本号不一致。");
if (process.platform !== "win32" || process.arch !== "x64") throw Error("请使用 Windows x64 Node.js 构建。");
fs.mkdirSync(dist, { recursive: true });
if (fs.realpathSync(dist) !== dist) throw Error("dist 不能是目录链接。");
if (fs.existsSync(output)) {
  if (fs.realpathSync(output) !== output || read("dist/AgentFusion-win64/build-info.json").product !== fusion.productName ||
      fs.existsSync(path.join(output, "agentfusion-data-root.txt"))) {
    throw Error("请先移走已有的便携目录，避免覆盖本地数据。");
  }
}
await import("./build_native.mjs");
const stage = fs.mkdtempSync(path.join(dist, ".portable-"));
function copy(source, target, filter) {
  fs.cpSync(source, path.join(stage, target), {
    recursive: true,
    filter(file) {
      const stat = fs.lstatSync(file);
      if (stat.isSymbolicLink()) throw Error("发布目录不允许链接 " + file);
      return !filter || filter(file, stat);
    },
  });
}
function json(file, data) {
  fs.writeFileSync(path.join(stage, file), JSON.stringify(data, null, 2) + "\n");
}
copy(path.join(root, "AgentFusion.exe"), "AgentFusion.exe");
copy(path.join(root, "LICENSE"), "LICENSE");
for (const name of ["purego", "x-sys"]) {
  copy(path.join(root, "native", "licenses", name, "LICENSE"), "licenses/" + name + "/LICENSE");
}
copy(process.execPath, "node/node.exe");
copy(path.join(path.dirname(process.execPath), "LICENSE"), "node/LICENSE");
copy(path.join(root, "src"), "src", (file, stat) => {
  const base = path.basename(file);
  if (stat.isDirectory()) return !base.startsWith(".") && base !== "node_modules";
  return /\.(?:c?js|cs|ps1)$/.test(base) || ["fusion-plugin.json", "LICENSE", "SKILL.md", "NOTICE.md"].includes(base);
});
json("package.json", { name, version, type, private: true, dependencies, engines, fusion });
// Only locked runtime dependencies. Never ship an entire development node_modules.
for (const [rel, spec] of Object.entries(lock.packages)) {
  if (!rel || spec.dev || (spec.os && !spec.os.includes("win32"))) continue;
  if (!/^node_modules\/(?:@[\w.-]+\/)?[\w.-]+$/.test(rel) || rel.includes("..") ||
      read(rel + "/package.json").version !== spec.version) {
    throw Error("依赖与锁文件不一致，请先运行 npm ci。依赖名为 " + rel);
  }
  copy(path.join(root, rel), rel, file => path.basename(file) !== "node_modules");
}
json("build-info.json", {
  product: fusion.productName, version, node: process.version, kernel: "AgentFusion",
  builtAt: new Date().toISOString(),
});

const previous = output + ".previous-" + Date.now();
const replacing = fs.existsSync(output);
if (replacing) fs.renameSync(output, previous);
try {
  fs.renameSync(stage, output);
} catch (error) {
  if (replacing) fs.renameSync(previous, output);
  throw error;
}
if (replacing) console.log("已保留上一份便携包", previous);
console.log("已生成原生桌面便携包", output);
