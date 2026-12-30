// Keep original tool output and details intact. The runner renders this
// separately so providers that only transport text also see execution state.
const guidance = {
  arguments: "按字段约束更正参数后再调用。",
  permission: "请遵守权限限制，等待授权或汇报阻碍，勿绕过审批。",
  not_found: "先用只读查询确认资源标识、路径或工作目录。",
  environment: "检查运行环境、工作目录和依赖，或改用可用工具。",
  transient: "等待服务恢复后再有限重试。",
  unavailable: "核对本轮可用工具名称与用途。",
  aborted: "操作已取消，停止重试。",
  execution: "检查上次输出并调整方案。",
  loop: "参考之前的调用结果，勿原样重试。",
};

export function recovery(kind, executed = false, tool) {
  let hint = guidance[kind];
  if (executed && tool?.readOnly !== true) {
    hint = "可能已部分生效，先核实当前状态，勿盲目重放。" + hint;
  }
  return { kind, executed, hint };
}

export function executionRecovery(tool, result, cause) {
  const text = result.content.find((block) => block?.type === "text")?.text || "";
  const code = cause?.code ?? result.details?.code ?? cause?.status ?? result.details?.status;
  const message = String(code ?? "") + " " + String(text).slice(0, 1000);
  let kind = "execution";
  // A stale edit precondition is not a missing file. Match before any
  // heuristic that might accidentally classify words inside the filename.
  if (tool.name === "edit" && code === "EDIT_MATCH_FAILED") kind = "arguments";
  else if (cause?.name === "AbortError" || /已中止|已取消|ABORT_ERR/.test(message)) kind = "aborted";
  else if (/EACCES|EPERM|permission denied|access denied|forbidden|权限不足|无权限|拒绝访问|未获授权|^(401|403) /i.test(message)) kind = "permission";
  else if (/spawn .*ENOENT|command not found|not recognized|No bash shell|MODULE_NOT_FOUND|未安装|仅在 Windows|无法启动|不是内部或外部命令|工作目录不存在/i.test(message)) kind = "environment";
  else if (/ENOENT|ENOTDIR|no such file|not found|does not exist|不存在|找不到文件|^404 /i.test(message)) kind = "not_found";
  else if (/ETIMEDOUT|ECONNRESET|ECONNREFUSED|EAI_AGAIN|EAGAIN|timed? ?out|temporarily unavailable|rate limit|超时|暂时不可用|^(408|429|50[234]) /i.test(message)) kind = "transient";
  else if (/EINVAL|invalid arguments?|参数|正则表达式无效|未找到匹配|oldText/i.test(message)) kind = "arguments";
  const info = recovery(kind, true, tool);
  if (tool.name === "edit" && kind === "arguments") {
    info.hint = "先 read 核对原文，oldText 必须唯一匹配，保留空白且去掉行号。";
  }
  return info;
}

export function recoveryText({ kind, executed, hint }) {
  return `[${kind} · ${executed ? "已调用工具" : "未执行"}] ${hint}`;
}
