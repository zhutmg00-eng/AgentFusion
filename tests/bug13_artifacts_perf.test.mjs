/**
 * BUG-13 性能基准与回归测试：
 * 固定规模合成数据集（20 项目 × 25 产物 × 5 版本 = 500 产物 / 2,500 版本），
 * 统计 homeView() 与 projectView() 的耗时与 SQLite 查询次数，并验证过滤、分页、
 * 缺失降级与有界巡检行为正确。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { performance } from "node:perf_hooks";
import { test } from "node:test";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { FileSpace } from "../src/harness/files.js";
import { ArtifactManager } from "../src/artifacts/manager.js";
import { DELIVER_ACTION_AGENT } from "../src/artifacts/rules.js";

test("BUG-13: 产物首页 homeView 与项目分页 projectView 避免全历史同步扫描（计时 + SQL 计数对比）", async (t) => {
  const dir = path.join(TEST_DATA_ROOT, `bug13-perf-${Date.now()}`);
  fs.mkdirSync(dir, { recursive: true });
  const store = new Store(path.join(dir, "perf.db"));
  const snapRoot = path.join(dir, "artifacts");
  const manager = new ArtifactManager({ store, root: snapRoot });
  t.after(() => store.close());

  const PROJECTS = 20;
  const ARTIFACTS_PER_PROJECT = 25;
  const VERSIONS_PER_ARTIFACT = 5;

  // 生成固定规模合成数据（每份内容 ~4KB，便于暴露同步全量读盘 + SHA-256 瓶颈）
  const bodyPad = "性能基准测试正文段落内容。".repeat(200);
  const projectIds = [];
  for (let p = 0; p < PROJECTS; p += 1) {
    const pid = `perf_proj_${String(p).padStart(2, "0")}`;
    projectIds.push(pid);
    const pdir = path.join(dir, "ws", pid);
    fs.mkdirSync(pdir, { recursive: true });
    store.createProject({ id: pid, name: `基准项目 ${p + 1}`, root_path: pdir });
    const sid = `perf_sess_${p}`;
    store.upsertHarnessSession({ session_id: sid, title: `基准会话 ${p + 1}`, project_id: pid });
    const space = new FileSpace({ sessionId: sid, root: path.join(dir, "files", sid), store });
    for (let a = 0; a < ARTIFACTS_PER_PROJECT; a += 1) {
      const name = `report-${String(a).padStart(2, "0")}.md`;
      for (let v = 1; v <= VERSIONS_PER_ARTIFACT; v += 1) {
        const rec = await space.save({ name, content: `# P${p} A${a} v${v}\n${bodyPad}` });
        const d = manager.deliver({ fileSpace: space, fileId: rec.file_id, action: DELIVER_ACTION_AGENT });
        assert.equal(d.ok, true);
      }
    }
  }

  // 统计 SQL 执行次数（包装 store.prepare 返回的 stmt.get / stmt.all / stmt.run）
  let sqlCount = 0;
  const origPrepare = store.prepare.bind(store);
  const wrappedStmts = new WeakMap();
  store.prepare = (sql) => {
    const stmt = origPrepare(sql);
    if (wrappedStmts.has(stmt)) return wrappedStmts.get(stmt);
    const proxy = new Proxy(stmt, {
      get(target, prop) {
        if (prop === "all" || prop === "get" || prop === "run") {
          return (...args) => {
            sqlCount += 1;
            return target[prop](...args);
          };
        }
        const val = target[prop];
        return typeof val === "function" ? val.bind(target) : val;
      },
    });
    wrappedStmts.set(stmt, proxy);
    return proxy;
  };

  // 1) 测量 homeView()
  sqlCount = 0;
  const t0 = performance.now();
  const home = manager.homeView({ latestPerProject: 3 });
  const homeMs = performance.now() - t0;
  const homeSql = sqlCount;

  assert.equal(home.groups.length, PROJECTS);
  assert.equal(home.groups[0].total, ARTIFACTS_PER_PROJECT);
  assert.equal(home.groups[0].latest.length, 3);

  // 2) 测量 projectView() 单页（limit=10）
  sqlCount = 0;
  const t1 = performance.now();
  const page = manager.projectView({ projectId: projectIds[0], offset: 0, limit: 10, q: "report-1" });
  const projMs = performance.now() - t1;
  const projSql = sqlCount;

  assert.equal(page.ok, true);
  assert.equal(page.total, 10); // report-10..19
  assert.equal(page.artifacts.length, 10);

  console.log(
    `[BUG-13 BENCH] dataset=${PROJECTS}p×${ARTIFACTS_PER_PROJECT}a×${VERSIONS_PER_ARTIFACT}v `
    + `homeView=${homeMs.toFixed(2)}ms (${homeSql} SQL) | projectView=${projMs.toFixed(2)}ms (${projSql} SQL)`,
  );

  // 优化后断言：homeView SQL 查询应为常数级（≤ 5 条，不再是 O(N) 500+ 条），
  // projectView SQL 查询也应为常数级（≤ 5 条，不再扫描全部版本与全量读盘）。
  assert.ok(homeSql <= 5, `homeView SQL 应为常数级（≤5），实际 ${homeSql} 条（${homeMs.toFixed(2)}ms）`);
  assert.ok(projSql <= 5, `projectView SQL 应为常数级（≤5），实际 ${projSql} 条（${projMs.toFixed(2)}ms）`);
  assert.ok(homeMs < 50, `homeView 耗时应 < 50ms，实际 ${homeMs.toFixed(2)}ms`);

  // 3) 校验缺失降级收敛：破坏单份成果全部快照后，经按需预览或后台有界巡检立即收敛为 missing 并从首页隐藏
  const targetArt = home.groups[0].latest[0];
  for (let v = 1; v <= VERSIONS_PER_ARTIFACT; v += 1) {
    const p = path.join(snapRoot, targetArt.artifact_id, `v${v}.md`);
    if (fs.existsSync(p)) fs.rmSync(p);
  }
  const liveFile = path.join(dir, "files", targetArt.session_id, targetArt.path);
  if (fs.existsSync(liveFile)) fs.rmSync(liveFile);
  const preview = manager.previewArtifact({ artifactId: targetArt.artifact_id });
  assert.equal(preview.ok, false);
  assert.equal(preview.code, 410);
  const homeAfter = manager.homeView({ latestPerProject: 3 });
  const g0After = homeAfter.groups.find((g) => g.project_id === home.groups[0].project_id);
  assert.equal(g0After.total, ARTIFACTS_PER_PROJECT - 1, "缺失成果收敛后首页总数应减少 1");
});
