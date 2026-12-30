/**
 * Artifacts 产物系统（docs/product-update/02-artifacts.md）模块入口。
 *
 *   rules.js    收录三道判断与内容校验 —— 纯决策逻辑，不读文件、不查库。
 *   manager.js  版本与快照管理、查询与丢失降级 —— 读写模型，但不调用模型。
 *
 * 使用方：harness/tools.js（task_file_save 的交付标注）、api/server.js（产物端点）。
 */
export {
  DELIVER_ACTION_AGENT,
  DELIVER_ACTION_USER,
  EXCLUDED_KINDS,
  classifySessionFile,
  evaluateAdmission,
  typeLabelOf,
  validateContent,
} from "./rules.js";

export {
  ArtifactManager,
  ARTIFACT_SNAPSHOT_ROOT,
  createArtifactManager,
} from "./manager.js";
