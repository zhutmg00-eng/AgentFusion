import "./_helpers/env.mjs";
import { after, test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";

import { testPath } from "./_helpers/env.mjs";
import { ToolRegistry } from "../src/kernel/tools/registry.js";
import { ToolExecutor } from "../src/kernel/tools/executor.js";
import {
  BUILTIN_TOOL_NAMES,
  READ_ONLY_BUILTIN_TOOL_NAMES,
  createBuiltinTools,
  createReadTool,
  resetResolvedShells,
  resolveBashShell,
  resolvePowerShell,
} from "../src/kernel/tools/builtins/index.js";

/* ------------------------------------------------------------------ helpers */

const ROOT = testPath("builtins");
fs.mkdirSync(ROOT, { recursive: true });

after(() => {
  try {
    fs.rmSync(ROOT, { recursive: true, force: true });
  } catch {
    /* a leftover temp dir is harmless */
  }
});

let workspaceSeq = 0;

/** A fresh, empty working directory for one test. */
function workspace(name) {
  workspaceSeq += 1;
  const dir = path.join(ROOT, `${String(workspaceSeq).padStart(2, "0")}-${name}`);
  fs.rmSync(dir, { recursive: true, force: true });
  fs.mkdirSync(dir, { recursive: true });
  return dir;
}

/** The 8 builtin tools of one working directory, keyed by name. */
function toolsFor(cwd, options) {
  return Object.fromEntries(createBuiltinTools(cwd, options).map((tool) => [tool.name, tool]));
}

/** A live (never aborted) signal, like the one ToolExecutor hands to a tool. */
function liveSignal() {
  return new AbortController().signal;
}

/** Concatenated text of a KernelToolReturn / KernelToolResult. */
function textOf(result) {
  return (result?.content || []).map((block) => block?.text ?? "").join("");
}

async function call(tool, args, ctx = {}) {
  return tool.execute(args, { signal: liveSignal(), ...ctx });
}

function writeFile(dir, relPath, content) {
  const abs = path.join(dir, relPath);
  fs.mkdirSync(path.dirname(abs), { recursive: true });
  fs.writeFileSync(abs, content, "utf8");
  return abs;
}

/* ------------------------------------------------------- registry surface */

test("createBuiltinTools：8 个工具齐全，name/parameters/readOnly/concurrency 符合契约", () => {
  const cwd = workspace("surface");
  const tools = createBuiltinTools(cwd);

  assert.equal(tools.length, 8);
  assert.deepEqual(
    tools.map((tool) => tool.name),
    ["read", "write", "edit", "bash", "powershell", "grep", "find", "ls"],
  );
  assert.deepEqual([...BUILTIN_TOOL_NAMES], tools.map((tool) => tool.name));

  const expectedReadOnly = { read: true, write: false, edit: false, bash: false, powershell: false, grep: true, find: true, ls: true };
  assert.deepEqual([...READ_ONLY_BUILTIN_TOOL_NAMES], ["read", "grep", "find", "ls"]);

  for (const tool of tools) {
    assert.equal(tool.label, tool.name);
    assert.equal(tool.source, "builtin");
    assert.equal(typeof tool.description, "string");
    assert.ok(tool.description.length > 20, `${tool.name} 的 description 太短`);
    assert.equal(tool.parameters.type, "object");
    assert.equal(typeof tool.execute, "function");

    assert.equal(tool.readOnly, expectedReadOnly[tool.name], `${tool.name}.readOnly`);
    assert.equal(tool.concurrency, expectedReadOnly[tool.name] ? "safe" : "exclusive", `${tool.name}.concurrency`);
  }

  // Parameter names must stay compatible with the pi schemas the models know.
  const params = Object.fromEntries(tools.map((tool) => [tool.name, tool.parameters]));
  assert.deepEqual(Object.keys(params.read.properties).sort(), ["limit", "offset", "path"]);
  assert.deepEqual(params.read.required, ["path"]);
  assert.deepEqual(Object.keys(params.write.properties).sort(), ["content", "path"]);
  assert.deepEqual(params.write.required, ["path", "content"]);
  assert.deepEqual(Object.keys(params.edit.properties).sort(), ["edits", "path"]);
  assert.deepEqual(params.edit.required, ["path", "edits"]);
  assert.deepEqual(Object.keys(params.edit.properties.edits.items.properties).sort(), ["newText", "oldText"]);
  assert.deepEqual(Object.keys(params.bash.properties).sort(), ["command", "timeout"]);
  assert.deepEqual(params.bash.required, ["command"]);
  assert.deepEqual(Object.keys(params.powershell.properties).sort(), ["command", "timeout"]);
  assert.deepEqual(params.powershell.required, ["command"]);
  assert.deepEqual(Object.keys(params.grep.properties).sort(), [
    "context",
    "glob",
    "ignoreCase",
    "limit",
    "literal",
    "path",
    "pattern",
  ]);
  assert.deepEqual(params.grep.required, ["pattern"]);
  assert.deepEqual(Object.keys(params.find.properties).sort(), ["limit", "path", "pattern"]);
  assert.deepEqual(params.find.required, ["pattern"]);
  assert.deepEqual(Object.keys(params.ls.properties).sort(), ["limit", "path"]);
  assert.deepEqual(params.ls.required, undefined, "ls 没有必填参数");

  // An empty cwd falls back to process.cwd() instead of throwing.
  const fallback = createBuiltinTools("");
  assert.equal(fallback.length, 8);

  // Every definition registers cleanly into the kernel registry.
  const registry = new ToolRegistry();
  registry.registerMany(tools, { source: "builtin" });
  assert.deepEqual(registry.names().sort(), [...BUILTIN_TOOL_NAMES].sort());
});

/* -------------------------------------------------------------------- read */

test("read：行号、offset/limit、截断提示与错误路径", async () => {
  const cwd = workspace("read");
  const tools = toolsFor(cwd);
  const body = ["line one", "line two", "line three", "line four", "line five"].join("\n");
  writeFile(cwd, "notes.txt", `${body}\n`);
  writeFile(cwd, "empty.txt", "");

  const whole = await call(tools.read, { path: "notes.txt" });
  assert.equal(whole.isError, undefined);
  const text = textOf(whole);
  assert.match(text, /1\| line one/);
  assert.match(text, /5\| line five/);
  assert.equal(text.split("\n").length, 5, "5 行文件应输出 5 行，不带多余空行");

  // offset is 1-indexed, limit caps the number of lines.
  const slice = await call(tools.read, { path: "notes.txt", offset: 3, limit: 2 });
  const sliceText = textOf(slice);
  assert.match(sliceText, /3\| line three/);
  assert.match(sliceText, /4\| line four/);
  assert.ok(!sliceText.includes("line five"));
  assert.ok(!sliceText.includes("line two"));

  // Absolute paths work too.
  const absolute = await call(tools.read, { path: path.join(cwd, "notes.txt") });
  assert.equal(textOf(absolute), text);

  // Empty file is not an error.
  const empty = await call(tools.read, { path: "empty.txt" });
  assert.equal(empty.isError, undefined);
  assert.match(textOf(empty), /空文件/);

  // Missing file / missing arg / directory are tool errors, never throws.
  const missing = await call(tools.read, { path: "nope.txt" });
  assert.equal(missing.isError, true);
  assert.match(textOf(missing), /文件不存在/);

  const noPath = await call(tools.read, {});
  assert.equal(noPath.isError, true);
  assert.match(textOf(noPath), /path/);

  fs.mkdirSync(path.join(cwd, "adir"), { recursive: true });
  const directory = await call(tools.read, { path: "adir" });
  assert.equal(directory.isError, true);
  assert.match(textOf(directory), /目录/);

  const beyond = await call(tools.read, { path: "notes.txt", offset: 99 });
  assert.equal(beyond.isError, true);
  assert.match(textOf(beyond), /超出文件末尾/);

  // The default line budget truncates with an actionable continuation hint.
  writeFile(cwd, "long.txt", `${Array.from({ length: 20 }, (_, i) => `row ${i + 1}`).join("\n")}\n`);
  const capped = createReadTool(cwd, { maxLines: 4 });
  const truncated = await call(capped, { path: "long.txt" });
  const truncatedText = textOf(truncated);
  assert.match(truncatedText, /4\| row 4/);
  assert.ok(!truncatedText.includes("row 5"), "超过上限的行不应出现");
  assert.match(truncatedText, /被截断/);
  assert.match(truncatedText, /offset=5/, "截断提示要给出续读用的 offset");

  // Continuing from that offset reads the rest.
  const rest = await call(capped, { path: "long.txt", offset: 5, limit: 2 });
  assert.match(textOf(rest), /5\| row 5/);
  assert.match(textOf(rest), /6\| row 6/);

  // The streaming path (large files) yields the same output as the buffered one.
  const streaming = createReadTool(cwd, { maxLines: 4, smallFileBytes: 0 });
  const streamed = await call(streaming, { path: "long.txt" });
  assert.equal(textOf(streamed), truncatedText, "流式读取应与整读结果一致");
  const streamedSlice = await call(streaming, { path: "long.txt", offset: 7, limit: 2 });
  assert.match(textOf(streamedSlice), /^\s+7\| row 7\n\s+8\| row 8\n\n\[显示第 7-8 行.*offset=9/);

  // ...and still refuses to dump binary content.
  fs.writeFileSync(path.join(cwd, "blob.bin"), Buffer.from([0x41, 0x00, 0x42, 0x00]));
  const binaryBuffered = await call(tools.read, { path: "blob.bin" });
  assert.equal(binaryBuffered.isError, true);
  assert.match(textOf(binaryBuffered), /二进制/);
  const binaryStreamed = await call(streaming, { path: "blob.bin" });
  assert.equal(binaryStreamed.isError, true);
  assert.match(textOf(binaryStreamed), /二进制/);
});

/* ------------------------------------------------------------------- write */

test("write：自动创建父目录、覆盖写入、参数校验", async () => {
  const cwd = workspace("write");
  const tools = toolsFor(cwd);

  const created = await call(tools.write, { path: "deep/nested/hello.txt", content: "hello 世界\n" });
  assert.equal(created.isError, undefined);
  assert.equal(fs.readFileSync(path.join(cwd, "deep/nested/hello.txt"), "utf8"), "hello 世界\n");
  const createdText = textOf(created);
  assert.match(createdText, /deep\/nested\/hello\.txt/);
  assert.match(createdText, /字节/, "成功文案包含字节数");
  assert.equal(created.details.bytes, Buffer.byteLength("hello 世界\n", "utf8"));

  // Overwrites an existing file completely.
  const overwritten = await call(tools.write, { path: "deep/nested/hello.txt", content: "second" });
  assert.equal(overwritten.isError, undefined);
  assert.equal(fs.readFileSync(path.join(cwd, "deep/nested/hello.txt"), "utf8"), "second");

  // Validation errors come back as isError, never as a throw.
  const noContent = await call(tools.write, { path: "x.txt" });
  assert.equal(noContent.isError, true);
  assert.match(textOf(noContent), /content/);
  assert.equal(fs.existsSync(path.join(cwd, "x.txt")), false);

  const badContent = await call(tools.write, { path: "x.txt", content: 123 });
  assert.equal(badContent.isError, true);

  const noPath = await call(tools.write, { content: "x" });
  assert.equal(noPath.isError, true);
  assert.match(textOf(noPath), /path/);
});

/* ------------------------------------------------------------ write→read→edit */

test("edit：write→read→edit 往返，唯一匹配，失败不落盘", async () => {
  const cwd = workspace("edit");
  const tools = toolsFor(cwd);

  const original = "alpha\nbeta\ngamma\ndelta\n";
  await call(tools.write, { path: "doc.txt", content: original });

  // read sees what write wrote
  const read1 = await call(tools.read, { path: "doc.txt" });
  assert.match(textOf(read1), /2\| beta/);

  // one edit
  const edited = await call(tools.edit, { path: "doc.txt", edits: [{ oldText: "beta", newText: "BETA" }] });
  assert.equal(edited.isError, undefined);
  assert.match(textOf(edited), /1 处/);
  assert.equal(fs.readFileSync(path.join(cwd, "doc.txt"), "utf8"), "alpha\nBETA\ngamma\ndelta\n");

  // several independent, non-overlapping edits match the ORIGINAL content
  const multi = await call(tools.edit, {
    path: "doc.txt",
    edits: [
      { oldText: "alpha", newText: "ALPHA" },
      { oldText: "gamma\ndelta", newText: "GAMMA\nDELTA!" },
    ],
  });
  assert.equal(multi.isError, undefined);
  assert.match(textOf(multi), /2 处/);
  assert.equal(fs.readFileSync(path.join(cwd, "doc.txt"), "utf8"), "ALPHA\nBETA\nGAMMA\nDELTA!\n");

  // legacy single-edit shape { path, oldText, newText }
  const legacy = await call(tools.edit, { path: "doc.txt", oldText: "BETA", newText: "beta" });
  assert.equal(legacy.isError, undefined);
  assert.equal(fs.readFileSync(path.join(cwd, "doc.txt"), "utf8"), "ALPHA\nbeta\nGAMMA\nDELTA!\n");

  // edits given as a JSON string (some models do that)
  const jsonEdits = await call(tools.edit, {
    path: "doc.txt",
    edits: JSON.stringify([{ oldText: "DELTA!", newText: "delta" }]),
  });
  assert.equal(jsonEdits.isError, undefined);
  const afterJson = "ALPHA\nbeta\nGAMMA\ndelta\n";
  assert.equal(fs.readFileSync(path.join(cwd, "doc.txt"), "utf8"), afterJson);

  /* ------------------------------- failure paths: NOTHING may be written */

  const notFound = await call(tools.edit, {
    path: "doc.txt",
    edits: [{ oldText: "does-not-exist", newText: "x" }],
  });
  assert.equal(notFound.isError, true);
  assert.match(textOf(notFound), /未找到匹配/);
  assert.equal(fs.readFileSync(path.join(cwd, "doc.txt"), "utf8"), afterJson, "失败的 edit 不得改写文件");

  writeFile(cwd, "dup.txt", "same\nother\nsame\n");
  const ambiguous = await call(tools.edit, { path: "dup.txt", edits: [{ oldText: "same", newText: "changed" }] });
  assert.equal(ambiguous.isError, true);
  assert.match(textOf(ambiguous), /不唯一/);
  assert.match(textOf(ambiguous), /2 次/);
  assert.equal(fs.readFileSync(path.join(cwd, "dup.txt"), "utf8"), "same\nother\nsame\n");

  // One bad edit among several: the good one must not be written either.
  const partial = await call(tools.edit, {
    path: "doc.txt",
    edits: [
      { oldText: "ALPHA", newText: "should-not-land" },
      { oldText: "missing-text", newText: "x" },
    ],
  });
  assert.equal(partial.isError, true);
  assert.equal(fs.readFileSync(path.join(cwd, "doc.txt"), "utf8"), afterJson, "任一 edit 失败时整次调用不落盘");

  // Overlapping edits are rejected.
  writeFile(cwd, "overlap.txt", "abcdef\n");
  const overlap = await call(tools.edit, {
    path: "overlap.txt",
    edits: [
      { oldText: "abcd", newText: "1" },
      { oldText: "cdef", newText: "2" },
    ],
  });
  assert.equal(overlap.isError, true);
  assert.match(textOf(overlap), /重叠/);
  assert.equal(fs.readFileSync(path.join(cwd, "overlap.txt"), "utf8"), "abcdef\n");

  // Other validation / error paths
  const missingFile = await call(tools.edit, { path: "nope.txt", edits: [{ oldText: "a", newText: "b" }] });
  assert.equal(missingFile.isError, true);
  assert.match(textOf(missingFile), /文件不存在/);

  const noEdits = await call(tools.edit, { path: "doc.txt" });
  assert.equal(noEdits.isError, true);
  assert.match(textOf(noEdits), /edits/);

  const emptyOld = await call(tools.edit, { path: "doc.txt", edits: [{ oldText: "", newText: "x" }] });
  assert.equal(emptyOld.isError, true);
  assert.match(textOf(emptyOld), /不能为空/);

  const noPath = await call(tools.edit, { edits: [{ oldText: "a", newText: "b" }] });
  assert.equal(noPath.isError, true);

  // CRLF files keep their line endings and still match LF-based oldText.
  writeFile(cwd, "crlf.txt", "one\r\ntwo\r\nthree\r\n");
  const crlf = await call(tools.edit, { path: "crlf.txt", edits: [{ oldText: "two", newText: "TWO" }] });
  assert.equal(crlf.isError, undefined);
  assert.equal(fs.readFileSync(path.join(cwd, "crlf.txt"), "utf8"), "one\r\nTWO\r\nthree\r\n");

  // Multi-line oldText with real newlines matches.
  const multiline = await call(tools.edit, { path: "doc.txt", edits: [{ oldText: "beta\nGAMMA", newText: "beta gamma" }] });
  assert.equal(multiline.isError, undefined);
  assert.equal(fs.readFileSync(path.join(cwd, "doc.txt"), "utf8"), "ALPHA\nbeta gamma\ndelta\n");
});

/* -------------------------------------------------------------------- bash */

test("bash/powershell shell 解析 memoize：首次真实解析，二次命中缓存，reset 后重新解析", () => {
  const countStats = () => {
    let stats = 0;
    const orig = fs.statSync;
    fs.statSync = (...args) => {
      stats += 1;
      return orig.apply(fs, args);
    };
    return () => {
      fs.statSync = orig;
      return stats;
    };
  };

  resetResolvedShells();
  try {
    // First call really probes the filesystem (Windows: PATH dirs × PATHEXT variants).
    const stop1 = countStats();
    const first = resolveBashShell();
    const firstStats = stop1();
    assert.ok(first && typeof first.file === "string" && Array.isArray(first.args));
    if (process.platform === "win32") assert.ok(firstStats > 0, "首次解析应真实探测文件系统");

    // Second call is served from the module cache: same object, zero statSync.
    const stop2 = countStats();
    const cached = resolveBashShell();
    const cachedStats = stop2();
    assert.equal(cached, first, "二次调用返回缓存对象");
    assert.equal(cachedStats, 0, "二次调用不应再触发 statSync");

    // Same for powershell (a `null` result on non-Windows is cached too).
    const stop3 = countStats();
    const psFirst = resolvePowerShell();
    const psStats = stop3();
    const stop4 = countStats();
    const psCached = resolvePowerShell();
    const psCachedStats = stop4();
    assert.equal(psCached, psFirst, "powershell 二次调用返回缓存值");
    assert.equal(psCachedStats, 0, "powershell 二次调用不应再触发 statSync");

    // resetResolvedShells drops the cache: the next call resolves again.
    resetResolvedShells();
    const stop5 = countStats();
    const reResolved = resolveBashShell();
    const reStats = stop5();
    assert.notEqual(reResolved, first, "reset 后应重新解析（新对象）");
    assert.deepEqual(
      { file: reResolved.file, args: reResolved.args, kind: reResolved.kind },
      { file: first.file, args: first.args, kind: first.kind },
      "重新解析结果与首次一致",
    );
    if (process.platform === "win32") assert.ok(reStats > 0, "reset 后应重新探测文件系统");
  } finally {
    resetResolvedShells();
  }
});

test("bash：echo / 退出码 / 超时 / cwd / 参数校验", { timeout: 60000 }, async () => {
  const cwd = workspace("bash");
  const tools = toolsFor(cwd);

  const echoed = await call(tools.bash, { command: "echo hello-builtin" });
  assert.equal(echoed.isError, undefined);
  assert.match(textOf(echoed), /hello-builtin/);
  assert.equal(echoed.details.exitCode, 0);

  // The command runs inside the tool cwd.
  const pwd = await call(tools.bash, { command: 'node -p "process.cwd()"' });
  assert.equal(pwd.isError, undefined);
  assert.ok(textOf(pwd).trim().endsWith(path.basename(cwd)), `cwd 应为 ${cwd}，实际 ${textOf(pwd).trim()}`);

  // stderr is merged into the output.
  const both = await call(tools.bash, { command: 'node -e "console.log(\'out\'); console.error(\'err\')"' });
  assert.equal(both.isError, undefined);
  assert.match(textOf(both), /out/);
  assert.match(textOf(both), /err/);

  // Non-zero exit: isError true, output preserved.
  const failing = await call(tools.bash, { command: 'node -e "console.log(\'boom\'); process.exit(2)"' });
  assert.equal(failing.isError, true);
  assert.match(textOf(failing), /boom/, "非 0 退出码必须保留输出");
  assert.match(textOf(failing), /2/, "退出码出现在输出里");
  assert.equal(failing.details.exitCode, 2);

  // Timeout kills the process tree and reports isError.
  const started = Date.now();
  const timedOut = await call(tools.bash, { command: 'node -e "setTimeout(() => {}, 30000)"', timeout: 0.6 });
  assert.equal(timedOut.isError, true);
  assert.match(textOf(timedOut), /超时/);
  assert.ok(Date.now() - started < 15000, "超时必须真的杀掉进程而不是等它结束");

  // Invalid arguments.
  const noCommand = await call(tools.bash, {});
  assert.equal(noCommand.isError, true);
  assert.match(textOf(noCommand), /command/);

  const badTimeout = await call(tools.bash, { command: "echo x", timeout: -1 });
  assert.equal(badTimeout.isError, true);
  assert.match(textOf(badTimeout), /timeout/);
});

/* -------------------------------------------------------------- powershell */

test("powershell：Windows 上执行，非 Windows 给出明确错误", { timeout: 60000 }, async () => {
  const cwd = workspace("powershell");
  const tools = toolsFor(cwd);

  if (process.platform !== "win32") {
    const unsupported = await call(tools.powershell, { command: "echo hi" });
    assert.equal(unsupported.isError, true);
    assert.match(textOf(unsupported), /Windows/);
    return;
  }

  const echoed = await call(tools.powershell, { command: "Write-Output 'hello-powershell'" });
  assert.equal(echoed.isError, undefined, textOf(echoed));
  assert.match(textOf(echoed), /hello-powershell/);
  assert.equal(echoed.details.exitCode, 0);

  // Non-zero exit: isError true with the output kept.
  const failing = await call(tools.powershell, { command: "Write-Output 'ps-boom'; exit 5" });
  assert.equal(failing.isError, true);
  assert.match(textOf(failing), /ps-boom/);
  assert.equal(failing.details.exitCode, 5);

  const noCommand = await call(tools.powershell, {});
  assert.equal(noCommand.isError, true);
  assert.match(textOf(noCommand), /command/);
});

/* -------------------------------------------------------------------- grep */

test("grep：literal / ignoreCase / glob / context / limit 与错误路径", async () => {
  const cwd = workspace("grep");
  const tools = toolsFor(cwd);

  writeFile(cwd, "src/a.js", "const Foo = 1;\nconst foo = 2;\n");
  writeFile(cwd, "src/b.ts", "export const foo = 3;\nexport const FOO = 4;\n");
  writeFile(cwd, "src/nested/c.json", '{"foo": true}\n');
  writeFile(cwd, "docs/readme.md", "nothing to see\n");
  // Must never be searched.
  writeFile(cwd, ".git/config", "FOOBAR_IGNORED\n");
  writeFile(cwd, "node_modules/pkg/index.js", "FOOBAR_IGNORED\n");

  const plain = await call(tools.grep, { pattern: "foo" });
  assert.equal(plain.isError, undefined);
  const plainText = textOf(plain);
  assert.match(plainText, /src\/a\.js:2: const foo = 2;/);
  assert.match(plainText, /src\/b\.ts:1: export const foo = 3;/);
  assert.match(plainText, /src\/nested\/c\.json:1: \{"foo": true\}/);
  assert.ok(!plainText.includes("const Foo"), "默认区分大小写，不得匹配 Foo");
  assert.equal(plain.details.matches, 3);

  const caseInsensitive = await call(tools.grep, { pattern: "foo", ignoreCase: true });
  const ciText = textOf(caseInsensitive);
  assert.match(ciText, /src\/a\.js:1: const Foo = 1;/);
  assert.match(ciText, /src\/b\.ts:2: export const FOO = 4;/);
  assert.equal(caseInsensitive.details.matches, 5);

  // Regex by default, literal on request.
  const asRegex = await call(tools.grep, { pattern: "c.nst" });
  assert.equal(asRegex.isError, undefined);
  assert.ok(asRegex.details.matches > 0, "正则里的 . 应匹配任意字符");
  const asLiteral = await call(tools.grep, { pattern: "c.nst", literal: true });
  assert.equal(asLiteral.isError, undefined);
  assert.match(textOf(asLiteral), /未找到匹配/);
  const literalHit = await call(tools.grep, { pattern: "{", literal: true });
  assert.equal(literalHit.isError, undefined, "literal 模式下 { 不应被当成非法正则");
  assert.match(textOf(literalHit), /src\/nested\/c\.json/);

  // glob filters on the root-relative path; `*.ts` matches the basename at any depth.
  const jsonOnly = await call(tools.grep, { pattern: "foo", glob: "**/*.json" });
  assert.match(textOf(jsonOnly), /src\/nested\/c\.json/);
  assert.ok(!textOf(jsonOnly).includes("src/a.js"));
  assert.equal(jsonOnly.details.matches, 1);

  const tsOnly = await call(tools.grep, { pattern: "foo", glob: "*.ts" });
  assert.match(textOf(tsOnly), /src\/b\.ts/);
  assert.ok(!textOf(tsOnly).includes("src/a.js"));

  // context lines use `path-line: text`; non-adjacent groups are separated by `--`.
  const withContext = await call(tools.grep, { pattern: "const foo = 2;", context: 1 });
  const contextText = textOf(withContext);
  assert.match(contextText, /src\/a\.js:2: const foo = 2;/);
  assert.match(contextText, /src\/a\.js-1: const Foo = 1;/);

  writeFile(cwd, "src/multi.txt", "one foo\nplain\nplain\nplain\ntwo foo\n");
  const separated = await call(tools.grep, { pattern: "foo", path: "src/multi.txt", context: 1 });
  const separatedText = textOf(separated);
  assert.match(separatedText, /src\/multi\.txt:1: one foo/);
  assert.match(separatedText, /src\/multi\.txt-2: plain/);
  assert.match(separatedText, /src\/multi\.txt:5: two foo/);
  assert.match(separatedText, /(^|\n)--(\n|$)/, "不相邻的匹配组之间要有 -- 分隔");
  fs.rmSync(path.join(cwd, "src/multi.txt")); // keep the other assertions' file set stable

  // limit + truncation notice.
  const limited = await call(tools.grep, { pattern: "foo", limit: 1 });
  assert.equal(limited.details.matches, 1);
  assert.equal(textOf(limited).split("\n").filter((line) => /^src\/[^ ].*:\d+: /.test(line)).length, 1);
  assert.match(textOf(limited), /截断/);

  // A single file can be searched directly.
  const oneFile = await call(tools.grep, { pattern: "foo", path: "src/a.js" });
  assert.match(textOf(oneFile), /src\/a\.js:2: const foo = 2;/);
  assert.equal(oneFile.details.matches, 1);

  // .git and node_modules are skipped.
  const ignored = await call(tools.grep, { pattern: "FOOBAR_IGNORED" });
  assert.equal(ignored.isError, undefined);
  assert.match(textOf(ignored), /未找到匹配/);
  assert.equal(ignored.details.matches, 0);

  // Errors
  const badRegex = await call(tools.grep, { pattern: "(" });
  assert.equal(badRegex.isError, true);
  assert.match(textOf(badRegex), /正则/);

  const noPath = await call(tools.grep, { pattern: "foo", path: "no-such-dir" });
  assert.equal(noPath.isError, true);
  assert.match(textOf(noPath), /路径不存在/);

  const noPattern = await call(tools.grep, {});
  assert.equal(noPattern.isError, true);
  assert.match(textOf(noPattern), /pattern/);
});

/* -------------------------------------------------------------------- find */

test("find：glob 递归、排序、limit、忽略目录与错误路径", async () => {
  const cwd = workspace("find");
  const tools = toolsFor(cwd);

  writeFile(cwd, "a.txt", "a");
  writeFile(cwd, "b.json", "{}");
  writeFile(cwd, "src/c.txt", "c");
  writeFile(cwd, "src/d.json", "{}");
  writeFile(cwd, "src/nested/e.json", "{}");
  writeFile(cwd, "src/nested/deep/f.ts", "export {};");
  writeFile(cwd, "node_modules/pkg/g.json", "{}");
  writeFile(cwd, ".git/h.json", "{}");

  const json = await call(tools.find, { pattern: "**/*.json" });
  assert.equal(json.isError, undefined);
  assert.deepEqual(textOf(json).split("\n"), ["b.json", "src/d.json", "src/nested/e.json"]);

  const txt = await call(tools.find, { pattern: "*.txt" });
  assert.deepEqual(textOf(txt).split("\n"), ["a.txt", "src/c.txt"], "*.txt 应匹配任意层级的 basename");

  const nested = await call(tools.find, { pattern: "src/**/*.ts" });
  assert.deepEqual(textOf(nested).split("\n"), ["src/nested/deep/f.ts"]);

  // Everything is relative to cwd and sorted; node_modules/.git never show up.
  const all = await call(tools.find, { pattern: "*", path: "src" });
  assert.deepEqual(textOf(all).split("\n"), [
    "src/c.txt",
    "src/d.json",
    "src/nested/",
    "src/nested/deep/",
    "src/nested/deep/f.ts",
    "src/nested/e.json",
  ]);

  const hidden = await call(tools.find, { pattern: "**/*.json", path: "." });
  assert.ok(!textOf(hidden).includes("node_modules"));
  assert.ok(!textOf(hidden).includes(".git"));

  // limit + notice
  const limited = await call(tools.find, { pattern: "*.txt", limit: 1 });
  assert.equal(limited.details.count, 1);
  assert.match(textOf(limited), /截断/);

  // No match is a successful "nothing found", not an error.
  const none = await call(tools.find, { pattern: "**/*.md" });
  assert.equal(none.isError, undefined);
  assert.match(textOf(none), /未找到匹配的文件/);

  // Errors
  const missing = await call(tools.find, { pattern: "*.ts", path: "no-such-dir" });
  assert.equal(missing.isError, true);
  assert.match(textOf(missing), /路径不存在/);

  const noPattern = await call(tools.find, {});
  assert.equal(noPattern.isError, true);
  assert.match(textOf(noPattern), /pattern/);
});

/* ---------------------------------------------------------------------- ls */

test("ls：排序、目录斜杠、limit、空目录与错误路径", async () => {
  const cwd = workspace("ls");
  const tools = toolsFor(cwd);

  fs.mkdirSync(path.join(cwd, "sub"), { recursive: true });
  writeFile(cwd, "zeta.txt", "z");
  writeFile(cwd, "beta.txt", "b");
  writeFile(cwd, "Alpha.txt", "a");
  fs.mkdirSync(path.join(cwd, "empty")); // an empty directory (created separately below)

  const listed = await call(tools.ls, {});
  assert.equal(listed.isError, undefined);
  assert.deepEqual(textOf(listed).split("\n"), ["Alpha.txt", "beta.txt", "empty/", "sub/", "zeta.txt"]);

  const limited = await call(tools.ls, { limit: 2 });
  assert.equal(limited.details.count, 2);
  assert.deepEqual(textOf(limited).split("\n").slice(0, 2), ["Alpha.txt", "beta.txt"]);
  assert.match(textOf(limited), /截断|上限/);

  const emptyDir = await call(tools.ls, { path: "empty" });
  assert.equal(emptyDir.isError, undefined);
  assert.match(textOf(emptyDir), /空目录/);

  const notADir = await call(tools.ls, { path: "beta.txt" });
  assert.equal(notADir.isError, true);
  assert.match(textOf(notADir), /不是目录/);

  const missing = await call(tools.ls, { path: "nope" });
  assert.equal(missing.isError, true);
  assert.match(textOf(missing), /路径不存在/);
});

/* --------------------------------------------------------- aborted signals */

test("signal 已中止时：8 个工具都尽快返回错误而不产生副作用", async () => {
  const cwd = workspace("aborted");
  const tools = toolsFor(cwd);
  writeFile(cwd, "existing.txt", "hello\n");

  const aborted = new AbortController();
  aborted.abort();
  const ctx = { signal: aborted.signal };

  const calls = [
    [tools.read, { path: "existing.txt" }],
    [tools.write, { path: "should-not-exist.txt", content: "nope" }],
    [tools.edit, { path: "existing.txt", edits: [{ oldText: "hello", newText: "bye" }] }],
    [tools.bash, { command: "echo should-not-run" }],
    [tools.powershell, { command: "Write-Output should-not-run" }],
    [tools.grep, { pattern: "hello" }],
    [tools.find, { pattern: "*.txt" }],
    [tools.ls, {}],
  ];

  for (const [tool, args] of calls) {
    const result = await tool.execute(args, ctx);
    assert.equal(result.isError, true, `${tool.name} 应在已中止的 signal 下返回错误`);
    assert.match(textOf(result), /中止/, `${tool.name} 的错误文案应说明已中止`);
  }

  assert.equal(fs.existsSync(path.join(cwd, "should-not-exist.txt")), false, "已中止的 write 不得落盘");
  assert.equal(fs.readFileSync(path.join(cwd, "existing.txt"), "utf8"), "hello\n", "已中止的 edit 不得落盘");

  // An in-flight bash command is killed when the signal fires.
  const controller = new AbortController();
  const pending = tools.bash.execute({ command: 'node -e "setTimeout(() => {}, 30000)"' }, { signal: controller.signal });
  setTimeout(() => controller.abort(), 150);
  const abortedRun = await pending;
  assert.equal(abortedRun.isError, true);
  assert.match(textOf(abortedRun), /中止/);
});

/* ------------------------------------------ ToolRegistry + ToolExecutor e2e */

test("集成：createBuiltinTools → ToolRegistry → ToolExecutor 跑通 write 与 read", async () => {
  const cwd = workspace("executor");
  const registry = new ToolRegistry();
  registry.registerMany(createBuiltinTools(cwd), { source: "builtin" });

  const executor = new ToolExecutor({ registry });
  const context = { sessionId: "sess_builtins", cwd, meta: {} };

  const written = await executor.execute({
    name: "write",
    args: { path: "out/result.txt", content: "第一行\n第二行\n" },
    callId: "call_write",
    context,
  });
  assert.equal(written.toolCallId, "call_write");
  assert.equal(written.toolName, "write");
  assert.equal(written.isError, false, textOf(written));
  assert.ok(Array.isArray(written.content) && written.content[0].type === "text");
  assert.equal(typeof written.durationMs, "number");
  assert.equal(fs.readFileSync(path.join(cwd, "out/result.txt"), "utf8"), "第一行\n第二行\n");

  const read = await executor.execute({
    name: "read",
    args: { path: "out/result.txt" },
    callId: "call_read",
    context,
  });
  assert.equal(read.isError, false, textOf(read));
  assert.match(textOf(read), /1\| 第一行/);
  assert.match(textOf(read), /2\| 第二行/);

  // A tool-level failure surfaces as an isError result, not as a throw.
  const failed = await executor.execute({
    name: "edit",
    args: { path: "out/result.txt", edits: [{ oldText: "不存在的文本", newText: "x" }] },
    callId: "call_edit",
    context,
  });
  assert.equal(failed.isError, true);
  assert.match(textOf(failed), /未找到匹配/);

  // readOnly policy (contract §M): a read-only context blocks the mutating tools.
  const blocked = await executor.execute({
    name: "write",
    args: { path: "blocked.txt", content: "nope" },
    callId: "call_blocked",
    context: { ...context, readOnly: true },
  });
  assert.equal(blocked.isError, true);
  assert.equal(blocked.blocked, true);
  assert.equal(fs.existsSync(path.join(cwd, "blocked.txt")), false);

  // ...but read-only tools still run in that context.
  const allowedRead = await executor.execute({
    name: "read",
    args: { path: "out/result.txt" },
    callId: "call_readonly",
    context: { ...context, readOnly: true },
  });
  assert.equal(allowedRead.isError, false, textOf(allowedRead));

  // A batch: safe tools run together, results keep their input order.
  const batch = await executor.executeBatch(
    [
      { id: "b1", name: "ls", args: { path: "." } },
      { id: "b2", name: "find", args: { pattern: "*.txt" } },
      { id: "b3", name: "grep", args: { pattern: "第二行" } },
    ],
    { context },
  );
  assert.equal(batch.length, 3);
  assert.deepEqual(batch.map((result) => result.toolCallId), ["b1", "b2", "b3"]);
  assert.ok(batch.every((result) => result.isError === false), "并行批次里的只读工具都应成功");
  assert.match(textOf(batch[0]), /out\//);
  assert.match(textOf(batch[1]), /out\/result\.txt/);
  assert.match(textOf(batch[2]), /out\/result\.txt:2: 第二行/);
});
