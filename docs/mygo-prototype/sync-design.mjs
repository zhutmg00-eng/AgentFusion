// Build-time import only. The native executable never loads a JavaScript runtime.
import { readFileSync, writeFileSync } from "node:fs";
import { FILE_ICONS, UI_ICONS, UI_SOLID_ICONS } from "../../web/js/icons.js";
import { FILE_KINDS } from "../../web/js/ui.js";

const css = readFileSync(new URL("../../web/refine.css", import.meta.url), "utf8");
function palette(selector) {
  const start = css.indexOf(selector);
  if (start < 0) throw Error("Missing palette " + selector);
  const block = css.slice(start, css.indexOf("}", start));
  const colors = {};
  for (const [, key, raw] of block.matchAll(/--([\w-]+):\s*(#[\da-f]{6}|rgba\([^)]+\));/gi)) {
    if (raw.startsWith("#")) colors[key] = raw;
    else {
      const [r,g,b,a] = raw.slice(5,-1).split(",").map(Number);
      colors[key] = "#" + [r,g,b,Math.round(a*255)].map(n => n.toString(16).padStart(2,"0")).join("");
    }
  }
  return colors;
}
const light = palette(":root {");
const dark = palette('[data-theme="dark"] {');
const colors = {};
for (const [name, value] of Object.entries(light)) {
  if (!dark[name]) throw Error("Missing dark color " + name);
  colors[name] = [value, dark[name]];
}
const tint = {};
for (const [, selectors, token] of css.matchAll(/((?:\.file-ico\[data-kind="\w+"\](?:,\s*)?)+)\s*\{\s*color:\s*var\(--([\w-]+)\)/g)) {
  for (const [,kind] of selectors.matchAll(/data-kind="(\w+)"/g)) tint[kind] = token;
}
const design = { colors, tint, kinds: FILE_KINDS, files: FILE_ICONS, icons: UI_ICONS, solid: UI_SOLID_ICONS };
const out = new URL("paper.json", import.meta.url);
const result = JSON.stringify(design, null, 2) + "\n";
if (process.argv.includes("--check")) {
  if (readFileSync(out,"utf8").replaceAll("\r\n","\n") !== result) throw Error("Run node sync-design.mjs to refresh paper.json");
} else writeFileSync(out, result);
console.log(Object.fromEntries(Object.entries(design).map(([key, map]) => [key,Object.keys(map).length])));
