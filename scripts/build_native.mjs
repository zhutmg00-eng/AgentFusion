// Build the Windows desktop outside the source tree, then refresh the one
// executable beside src/desktop/entry.js. A failed build leaves it intact.
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { assertNotC } from "../src/cdrive_guard.js";

if (process.platform !== "win32") throw new Error("此构建入口用于 Windows x64 桌面版。");
const root = fileURLToPath(new URL("../", import.meta.url));
const build = assertNotC(process.env.FUSION_BUILD_ROOT || path.resolve(root, "..", path.basename(root) + "Build"), "build root");
const output = path.join(build, "release");
const env = {
  ...process.env,
  GOCACHE: path.join(build, "go-cache"),
  GOTMPDIR: path.join(build, "tmp"),
};
fs.mkdirSync(env.GOTMPDIR, { recursive: true });
execFileSync("go", ["tool", "mygo", "build", "-platform", "windows/amd64", "-skip-installer", "-o", output], {
  cwd: path.join(root, "native"), env, stdio: "inherit",
});

const binary = path.join(output, "windows-amd64", "AgentFusion.exe");
const dest = path.join(root, "AgentFusion.exe");
const pending = dest + "." + process.pid + ".tmp";
fs.copyFileSync(binary, pending, fs.constants.COPYFILE_EXCL);
try {
  fs.renameSync(pending, dest);
} catch (error) {
  fs.unlinkSync(pending);
  throw new Error("无法替换根目录的 EXE，请关闭运行中的 AgentFusion 后重试。原程序已保留。", { cause: error });
}
console.log("已更新原生桌面程序", dest);
