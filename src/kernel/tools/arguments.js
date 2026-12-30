import Ajv from "ajv";
import Ajv2019 from "ajv/dist/2019.js";
import Ajv2020 from "ajv/dist/2020.js";
import { AmbiguousToolArgument, repairSchemaValue } from "../../engine/tool_accuracy.js";

// No remote schema loading, defaults, removal of unknown keys or Ajv coercion.
// Compile once per registered schema, without retaining retired MCP registries.
const validators = new WeakMap();
const compilers = new Map();

function validatorFor(schema) {
  if (validators.has(schema)) return validators.get(schema);
  const draft = schema.$schema || "";
  const Compiler = draft.includes("2020-12") ? Ajv2020 : draft.includes("2019-09") ? Ajv2019 : Ajv;
  if (!compilers.has(Compiler)) {
    compilers.set(Compiler, new Compiler({
      strict: false, strictNumbers: true, ownProperties: true, addUsedSchema: false,
      validateFormats: false, logger: false,
    }));
  }
  const compiler = compilers.get(Compiler);
  try {
    const validate = compiler.compile(schema);
    if (validate.$async) throw new Error("不支持异步 Schema");
    validators.set(schema, validate);
    return validate;
  } finally {
    compiler.removeSchema(schema);
  }
}

function describeError(error, schema) {
  const { instancePath, keyword, params, message } = error;
  const field = params.missingProperty ?? params.additionalProperty ?? params.unevaluatedProperty;
  const path = instancePath + (field == null ? "" : "/" + field);
  let reason = message;
  if (keyword === "required") reason = "缺少必填字段";
  if (keyword === "additionalProperties") reason = "未定义的字段，请移除或更正字段名";
  if (keyword === "type") reason = "应为 " + params.type;
  if (keyword === "enum") reason = "可选值 " + JSON.stringify(params.allowedValues.slice(0, 8));
  if (keyword === "const") reason = "应为 " + JSON.stringify(params.allowedValue);
  // For nested errors describe the enclosing item, not just its top-level array.
  let parent = schema;
  for (const part of instancePath.split("/").slice(1)) {
    const key = part.replaceAll("~1", "/").replaceAll("~0", "~");
    parent = parent?.type === "array" ? parent.items : parent?.properties?.[key];
  }
  const scope = parent?.properties ? parent : schema;
  const keys = Object.entries(scope.properties || {}).slice(0, 10).map(([key, prop]) =>
    key + (scope.required?.includes(key) ? "*" : "") + (prop?.type ? ":" + prop.type : ""));
  const usage = keys.length ? " 参数（*必填）" + keys.join(", ").slice(0, 200) : "";
  return "参数校验失败 " + (path || "/").slice(0, 160) + " " + reason.slice(0, 180) + "。" + usage;
}

// The edit builtin has always accepted one exact oldText/newText pair.
// Canonicalize only this explicit legacy form, before approval and validation.
function legacyEdit(args) {
  if (typeof args.oldText === "string" && typeof args.newText === "string" && !Object.hasOwn(args, "edits")) {
    const { oldText, newText, ...rest } = args;
    return { ...rest, edits: [{ oldText, newText }] };
  }
  if (args.edits && typeof args.edits === "object" && !Array.isArray(args.edits)) {
    return { ...args, edits: [args.edits] };
  }
  return args;
}

export function checkArguments(tool, args, repair = true) {
  const schema = tool.parameters;
  if (!schema) return { args };
  try {
    const validate = validatorFor(schema);
    if (validate(args)) return { args };
    if (repair) {
      let candidate;
      try { candidate = repairSchemaValue(args, schema); }
      catch (err) {
        if (!(err instanceof AmbiguousToolArgument)) throw err;
        return { error: describeError(validate.errors[0], schema) + " " + err.message, kind: "arguments" };
      }
      const fixed = tool.source === "builtin" && tool.name === "edit"
        ? legacyEdit(candidate) : candidate;
      if (validate(fixed)) return { args: fixed };
    }
    return { error: describeError(validate.errors[0], schema), kind: "arguments" };
  } catch {
    return { error: "工具参数 Schema 无法校验，请检查工具定义。", kind: "environment" };
  }
}
