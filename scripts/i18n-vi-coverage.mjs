#!/usr/bin/env node
/**
 * Leftover-Chinese gate for VI and EN UI. One entry runs every class for BOTH
 * languages by default (fail if either has leftovers):
 *
 *   node scripts/i18n-vi-coverage.mjs            # all checks × VI+EN
 *   node scripts/i18n-vi-coverage.mjs --lang=en  # English only
 *   node scripts/i18n-vi-coverage.mjs --lang=vi  # Vietnamese only
 *   node scripts/i18n-vi-coverage.mjs --only=css,go
 *   node scripts/i18n-vi-coverage.mjs --skip=ast
 *
 * Checks (names usable with --only / --skip):
 *   strings  Chinese display strings in UI sources must translate via the REAL
 *            web/i18n.js under the selected language(s).
 *   wiring   Standalone pages load /boot.js + /i18n.js (lang-independent).
 *   shadow   Shadow DOM reachability + jsdom probe (runs per language).
 *   css      Han inside CSS `content:` (lang-independent).
 *   go       Han literals in internal/**\/*.go outside GO_HAN_ALLOWLIST.
 *   ast      scripts/i18n-vi-leftover-ast.mjs under real lfTranslate (per lang).
 *   units    Digit+unit / short-affix probes (7 项, 较Foo, …) must translate.
 *
 * Test helpers: import { … } from "./i18n-vi-coverage.mjs"
 */
import { existsSync, readFileSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { createContext, runInContext, Script } from "node:vm";
import { findLeftoverAst, formatAstLeftovers } from "./i18n-vi-leftover-ast.mjs";

const __dirname = dirname(fileURLToPath(import.meta.url));
const REPO = resolve(process.env.LF_REPO || join(__dirname, ".."));

const HAN = /[\u3400-\u9fff]/;
const HAN_CHARS = /[\u3400-\u9fff]/;

/** Attrs rewritten by web/i18n.js */
const ATTR_NAMES =
  "title|placeholder|alt|aria-label|aria-placeholder|aria-description|aria-roledescription|data-tip|data-tooltip|data-title";

/**
 * Han-run probes that are never bare DOM text nodes. Each entry must name the
 * filled parent sample that already translates clean under real lfTranslate.
 * findMissing does NOT skip *-han-run failures unless listed here.
 */
export const ALLOWLIST_HAN_RUNS = [
  // Round 5: all 29 runtime fragments got their own dict keys — keep empty
  // unless a future probe is proven non-DOM with a filled parent sample.
];

/**
 * Exact strings that are intentional non-UI (internal keys, comparisons)
 * or out of scope. Each entry needs a reason.
 */
export const ALLOWLIST = [
  {
    text: "本",
    reason: "single-char fragment excluded by i18n.js (≥3 Han); EN-only stub",
  },
  {
    text: "该",
    reason: "single-char fragment excluded by i18n.js (≥3 Han); EN-only stub",
  },
  // Sample fills with empty refs.length / refs.join — not a real runtime string.
  {
    text: "规则仍被  个引用（），请先解除引用",
    reason: "coverage sample with empty ref count/names; real string uses %s holes",
  },
  {
    text: "技能仍被  个引用（），请先解除引用",
    reason: "coverage sample with empty ref count/names; real string uses %s holes",
  },
  {
    text: "沙箱仍被  个引用（），请先解除引用",
    reason: "coverage sample with empty ref count/names; real string uses %s holes",
  },
  {
    text: "资产仍被  个引用（），请先解除引用",
    reason: "coverage sample with empty ref count/names; real string uses %s holes",
  },
  {
    text: "Skill仍被  个Skill引用（），请先解除引用",
    reason: "coverage sample with empty ref count/names",
  },
  {
    text: "Skill仍被  个引用（），请先解除引用",
    reason: "coverage sample with empty ref count/names",
  },
  {
    text: "MCP仍被  个引用（），请先解除引用",
    reason: "coverage sample with empty ref count/names",
  },
  {
    text: "SOP仍被  个引用（），请先解除引用",
    reason: "coverage sample with empty ref count/names",
  },
  {
    text: "规则 ·",
    reason: "truncated HTML-in-JS sample crumb from flows chrome; not standalone UI",
  },
  {
    text: "技能 ·",
    reason: "truncated HTML-in-JS sample crumb from flows chrome; not standalone UI",
  },
  {
    text: "资产 ·",
    reason: "truncated HTML-in-JS sample crumb from flows chrome; not standalone UI",
  },
  {
    text: "%s 成功 / %s 失败${view.firstPass!=null?",
    reason: "broken extract of nested template ternary — incomplete source slice",
  },
  {
    text: ",'保存项目设置时同时清空 Workspace 与 Iteration，已导入的需求不受影响。',",
    reason: "JS array literal slice mis-extracted as display string",
  },
  {
    text: "%s %s)} %s %s %s %s}、%s；留空则回退字段。', )} %s %s)} %s)}",
    reason: "broken nested-template extract from project-webhooks field help",
  },
  {
    text: ").replace(\n                    /^通用/,",
    reason: "JSX source slice from QuickAccessWizard",
  },
  {
    text: "}\" data-mode=\"source\">📄 源码</button>\n              </div>\n            ` :",
    reason: "broken HTML-in-JS slice from runs.js source toggle",
  },
  {
    text: ">可选强度<select data-catalog-effort-mode aria-label=",
    reason: "broken HTML attribute slice from workbench.js",
  },
  {
    text: ">取消</button><button type=",
    reason: "broken HTML slice from workbench.js dialog buttons",
  },
];

/**
 * Path allowlist: unit-test / fixture sources that are not shipped UI.
 * Matched against repo-relative paths.
 */
export const ALLOWLIST_PATHS = [
  {
    re: /_test\.js$/i,
    reason: "web/*_test.js harness fixtures — not shipped UI",
  },
  {
    re: /\.(?:test|spec)\.[jt]sx?$/i,
    reason: "vitest/jest sources under chatbot/src — not shipped UI",
  },
  {
    re: /\/hui_fake_dom\.js$/i,
    reason: "test DOM stub",
  },
];

const ALLOWLIST_SET = new Set(ALLOWLIST.map((a) => a.text));

export function isPathAllowlisted(relPath) {
  const p = String(relPath || "").replace(/\\/g, "/");
  return ALLOWLIST_PATHS.some((a) => a.re.test(p));
}

const SKIP_DIRS = new Set([
  "monaco",
  "node_modules",
  "vscode-web",
  "native-chat",
  ".git",
]);

export function loadDict(relPath = "web/i18n-vi.js", globalName = "LF_I18N_VI") {
  const code = readFileSync(join(REPO, relPath), "utf8");
  const ctx = createContext({ window: {} });
  runInContext(code, ctx, { filename: relPath });
  const dict = ctx.window[globalName];
  if (!dict || typeof dict !== "object") {
    throw new Error(`Failed to load ${globalName} from ${relPath}`);
  }
  return dict;
}

const _runtimeTranslatorCache = new Map();

export function normalizeCoverageLang(lang) {
  return String(lang || "vi").toLowerCase() === "en" ? "en" : "vi";
}

function dictMetaForLang(lang) {
  return lang === "en"
    ? { file: "i18n-en.js", global: "LF_I18N_EN" }
    : { file: "i18n-vi.js", global: "LF_I18N_VI" };
}

/**
 * Load the REAL web/i18n.js translator (lfTranslate) in a minimal DOM so
 * coverage matches Chrome runtime — not the looser createTranslator() mirror.
 * Prefers jsdom from webtest; falls back to a tiny document stub.
 *
 * options.lang: "vi" (default) or "en" — sets data-lang and loads LF_I18N_*.
 * options.dict: optional dict object override for the selected language.
 */
export function createRuntimeTranslator(options = {}) {
  const repo = options.repo || REPO;
  const lang = normalizeCoverageLang(options.lang);
  const dictOverride = options.dict;
  const cacheKey = lang;
  if (!dictOverride && _runtimeTranslatorCache.has(cacheKey)) {
    return _runtimeTranslatorCache.get(cacheKey);
  }
  const meta = dictMetaForLang(lang);

  try {
    const require = createRequire(join(repo, "webtest", "package.json"));
    const { JSDOM } = require("jsdom");
    const dom = new JSDOM(
      `<!doctype html><html data-lang="${lang}" lang="${lang}"><body></body></html>`,
      { url: "http://127.0.0.1/", runScripts: "outside-only" },
    );
    const ctx = dom.getInternalVMContext();
    if (dictOverride) {
      ctx.window[meta.global] = dictOverride;
    } else {
      new Script(readFileSync(join(repo, "web", meta.file), "utf8"), {
        filename: meta.file,
      }).runInContext(ctx);
    }
    new Script(readFileSync(join(repo, "web", "i18n.js"), "utf8"), {
      filename: "i18n.js",
    }).runInContext(ctx);
    if (typeof ctx.window.lfTranslate !== "function") {
      throw new Error("lfTranslate missing after loading web/i18n.js");
    }
    const translate = (text) => ctx.window.lfTranslate(String(text ?? ""));
    const result = {
      translate,
      lfTranslate: translate,
      window: ctx.window,
      dict: ctx.window[meta.global] || dictOverride || {},
      lang,
    };
    if (!dictOverride) _runtimeTranslatorCache.set(cacheKey, result);
    return result;
  } catch (err) {
    // Fallback: minimal fake DOM + vm (no jsdom) — still real i18n.js logic.
    const fakeDoc = {
      documentElement: {
        dataset: { lang },
        lang,
        classList: { contains: () => false, add() {}, remove() {} },
      },
      body: null,
      readyState: "complete",
      title: "",
      querySelectorAll: () => [],
      querySelector: () => null,
      addEventListener() {},
      createTreeWalker: () => ({ nextNode: () => null }),
    };
    const fakeWindow = {
      document: fakeDoc,
      confirm: (m) => m,
      alert() {},
      prompt: (m) => m,
      matchMedia: () => ({ matches: true }),
      setTimeout,
      MutationObserver: class {
        observe() {}
      },
      NodeFilter: {
        SHOW_TEXT: 4,
        SHOW_ELEMENT: 1,
        FILTER_ACCEPT: 1,
        FILTER_REJECT: 2,
      },
      AgentFlowSlidingTabs: undefined,
    };
    if (dictOverride) fakeWindow[meta.global] = dictOverride;
    fakeDoc.defaultView = fakeWindow;
    const ctx = createContext({
      window: fakeWindow,
      document: fakeDoc,
      localStorage: { getItem: () => null, setItem() {} },
      sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
      location: { reload() {} },
      NodeFilter: fakeWindow.NodeFilter,
      MutationObserver: fakeWindow.MutationObserver,
      requestAnimationFrame: (fn) => setTimeout(fn, 0),
      setTimeout,
      console,
      Element: class Element {},
    });
    if (!dictOverride) {
      runInContext(readFileSync(join(repo, "web", meta.file), "utf8"), ctx, {
        filename: meta.file,
      });
    }
    const i18nSrc = readFileSync(join(repo, "web", "i18n.js"), "utf8");
    runInContext(`var document = window.document;\n${i18nSrc}`, ctx, {
      filename: "i18n.js",
    });
    if (typeof fakeWindow.lfTranslate !== "function") {
      throw new Error(
        `createRuntimeTranslator failed to boot web/i18n.js (${err?.message || err})`,
      );
    }
    const translate = (text) => fakeWindow.lfTranslate(String(text ?? ""));
    const result = {
      translate,
      lfTranslate: translate,
      window: fakeWindow,
      dict: fakeWindow[meta.global] || dictOverride || {},
      lang,
    };
    if (!dictOverride) _runtimeTranslatorCache.set(cacheKey, result);
    return result;
  }
}

/** Drop cached runtime translator (tests that swap dict files). */
export function resetRuntimeTranslatorCache() {
  _runtimeTranslatorCache.clear();
}

/**
 * Digit/unit and short-affix probes that must translate clean under lfTranslate.
 * Catches fragments the AST skips when they only appear as lfT(zh,en,vi) keys.
 */
export const UNIT_FRAGMENT_PROBES = Object.freeze([
  "7 项",
  "7 轮",
  "7 亿",
  "7 万",
  "7 篇",
  "7 类",
  "7 位",
  "7 字",
  "7 值",
  "7等",
  "较Foo",
  "本Foo",
  "该Foo",
  "该月 7",
  "API_KEY值",
  "Foo等",
]);

export function findUnitFragmentLeftovers(options = {}) {
  const lang = normalizeCoverageLang(options.lang);
  const translate =
    options.translate ||
    createRuntimeTranslator({ repo: options.repo || REPO, lang }).translate;
  const leftovers = [];
  for (const text of UNIT_FRAGMENT_PROBES) {
    const out = translate(text);
    if (HAN.test(out)) leftovers.push({ text, out, lang });
  }
  return leftovers;
}

function walk(dir, pred, out = []) {
  let entries;
  try {
    entries = readdirSync(dir);
  } catch {
    return out;
  }
  for (const name of entries) {
    if (SKIP_DIRS.has(name)) continue;
    const p = join(dir, name);
    let st;
    try {
      st = statSync(p);
    } catch {
      continue;
    }
    if (st.isDirectory()) walk(p, pred, out);
    else if (pred(p)) out.push(p);
  }
  return out;
}

/** Chatbot preview shell(s): whichever of these exist. */
export const CHATBOT_PREVIEW_PAGES = ["chatbot/preview.html", "chatbot/public/preview.html"];

/**
 * UI source files scanned for Chinese display strings:
 * every web/**\/*.html, web/*.js, web/app/**, web/extensions/** (js/json/html),
 * chatbot/index.html + preview page(s), chatbot/src/** (js/jsx/ts/tsx, fixtures too).
 */
export function listSourceFiles(repo = REPO) {
  const files = new Set();
  const web = join(repo, "web");
  const add = (p) => files.add(resolve(p));

  add(join(web, "index.html"));
  for (const f of walk(web, (p) => p.endsWith(".html"))) add(f);
  for (const f of walk(join(web, "app"), (p) => p.endsWith(".js"))) add(f);
  for (const f of walk(join(web, "extensions"), (p) => /\.(?:js|mjs|json|html)$/.test(p))) {
    add(f);
  }
  for (const name of readdirSync(web)) {
    if (!name.endsWith(".js")) continue;
    if (/^i18n(-|$)/.test(name)) continue;
    add(join(web, name));
  }
  add(join(repo, "chatbot/index.html"));
  for (const rel of CHATBOT_PREVIEW_PAGES) {
    if (existsSync(join(repo, rel))) add(join(repo, rel));
  }
  for (const f of walk(join(repo, "chatbot/src"), (p) => /\.(?:js|jsx|ts|tsx)$/.test(p))) {
    add(f);
  }
  return [...files].sort();
}

/**
 * Strip // and /* *\/ comments (JS) or HTML comments, preserving string bodies
 * and line numbers (comments replaced with spaces).
 */
export function stripComments(src, isHtml = false) {
  if (isHtml) {
    return src.replace(/<!--[\s\S]*?-->/g, (m) =>
      m.replace(/[^\n]/g, " "),
    );
  }
  let out = "";
  let i = 0;
  let state = "code";
  while (i < src.length) {
    const c = src[i];
    const n = src[i + 1];
    if (state === "code") {
      if (c === "/" && n === "/") {
        state = "line";
        out += "  ";
        i += 2;
        continue;
      }
      if (c === "/" && n === "*") {
        state = "block";
        out += "  ";
        i += 2;
        continue;
      }
      if (c === "'") {
        state = "s";
        out += c;
        i++;
        continue;
      }
      if (c === '"') {
        state = "d";
        out += c;
        i++;
        continue;
      }
      if (c === "`") {
        state = "t";
        out += c;
        i++;
        continue;
      }
      // regex literal: only when plausible (after = ( [ , : ! & | ? { ; or start)
      if (c === "/" && /[=(,:[!&|?{;]\s*$/.test(out)) {
        state = "re";
        out += c;
        i++;
        continue;
      }
      out += c;
      i++;
      continue;
    }
    if (state === "line") {
      if (c === "\n") {
        state = "code";
        out += c;
      } else out += " ";
      i++;
      continue;
    }
    if (state === "block") {
      if (c === "*" && n === "/") {
        state = "code";
        out += "  ";
        i += 2;
        continue;
      }
      out += c === "\n" ? "\n" : " ";
      i++;
      continue;
    }
    if (state === "s" || state === "d") {
      const q = state === "s" ? "'" : '"';
      out += c;
      if (c === "\\" && n != null) {
        out += n;
        i += 2;
        continue;
      }
      if (c === q) state = "code";
      i++;
      continue;
    }
    if (state === "t") {
      out += c;
      if (c === "\\" && n != null) {
        out += n;
        i += 2;
        continue;
      }
      if (c === "`") state = "code";
      i++;
      continue;
    }
    if (state === "re") {
      out += c;
      if (c === "\\" && n != null) {
        out += n;
        i += 2;
        continue;
      }
      if (c === "/" && !isInCharClass(out)) {
        // flags
        while (i + 1 < src.length && /[gimsuyvd]/.test(src[i + 1])) {
          i++;
          out += src[i];
        }
        state = "code";
      }
      i++;
      continue;
    }
  }
  return out;
}

function isInCharClass(out) {
  // Rough: odd number of unescaped [ since last /
  const slash = out.lastIndexOf("/");
  const slice = out.slice(slash + 1);
  let open = 0;
  for (let i = 0; i < slice.length; i++) {
    if (slice[i] === "\\" ) {
      i++;
      continue;
    }
    if (slice[i] === "[") open++;
    else if (slice[i] === "]" && open) open--;
  }
  return open > 0;
}

function unescapeJs(str) {
  return str.replace(/\\([\\'"nrtbfv0`])/g, (_, c) => {
    const map = {
      n: "\n",
      r: "\r",
      t: "\t",
      b: "\b",
      f: "\f",
      v: "\v",
      "0": "\0",
      "\\": "\\",
      "'": "'",
      '"': '"',
      "`": "`",
    };
    return map[c] ?? c;
  });
}

function skipQuoted(src, i, q) {
  i++;
  while (i < src.length) {
    const c = src[i];
    if (c === "\\") {
      i += 2;
      continue;
    }
    if (c === q) return i + 1;
    i++;
  }
  return i;
}

/**
 * Parse a template literal starting at src[i] === '`'.
 * Returns { end, raw, nested, quotes } where end is index after closing `.
 * Nested templates inside ${…} are collected separately (and not inlined into raw —
 * raw keeps a `${}` hole so normalizePlaceholders still works).
 * Chinese string/template literals nested in `${…}` expressions are listed in
 * `quotes` / `nested` so ternaries like `${cond?'版本历史':'选择版本回滚'}`
 * and `rows||'<div>还没有版本记录…</div>'` are not lost.
 */
function parseTemplateLiteral(src, i) {
  const start = i;
  i++; // opening `
  let raw = "";
  const nested = [];
  const quotes = [];
  while (i < src.length) {
    const c = src[i];
    if (c === "\\") {
      raw += src[i] + (src[i + 1] || "");
      i += 2;
      continue;
    }
    if (c === "`") {
      return { end: i + 1, raw, index: start, nested, quotes };
    }
    if (c === "$" && src[i + 1] === "{") {
      raw += "${";
      i += 2;
      let depth = 1;
      while (i < src.length && depth > 0) {
        const ch = src[i];
        if (ch === "\\") {
          raw += src[i] + (src[i + 1] || "");
          i += 2;
          continue;
        }
        if (ch === "`") {
          const inner = parseTemplateLiteral(src, i);
          nested.push({ raw: inner.raw, index: i });
          for (const n of inner.nested) nested.push(n);
          for (const q of inner.quotes || []) quotes.push(q);
          i = inner.end;
          continue;
        }
        if (ch === "'" || ch === '"') {
          const q = ch;
          const qStart = i;
          raw += q;
          i++;
          let body = "";
          while (i < src.length) {
            const cq = src[i];
            raw += cq;
            if (cq === "\\") {
              raw += src[i + 1] || "";
              body += src[i] + (src[i + 1] || "");
              i += 2;
              continue;
            }
            i++;
            if (cq === q) break;
            body += cq;
          }
          const text = unescapeJs(body);
          if (HAN.test(text)) {
            quotes.push({ raw: text, index: qStart, kind: "quote" });
          }
          continue;
        }
        if (ch === "{") depth++;
        else if (ch === "}") {
          depth--;
          if (depth === 0) {
            raw += "}";
            i++;
            break;
          }
        }
        // Keep expression source in raw so normalizePlaceholders / sample fills
        // still see `${escapeHTML(kind)}` etc.; quotes above capture UI ternaries.
        raw += ch;
        i++;
      }
      continue;
    }
    raw += c;
    i++;
  }
  return { end: i, raw, index: start, nested, quotes };
}

/**
 * Names that behave like lfT(zh, en[, vi]) in this file: the first argument is a
 * locale SOURCE key (never raw DOM text). Always includes `lfT`; also picks up
 * `const t = window.lfT` and thin `(zh,en,vi) => … lfT(…)` wrappers.
 */
export function detectLfTAliases(src) {
  const aliases = new Set(["lfT"]);
  for (const m of String(src || "").matchAll(
    /\b([A-Za-z_$][\w$]*)\s*=\s*(?:window\.)?lfT\b/g,
  )) {
    aliases.add(m[1]);
  }
  for (const m of String(src || "").matchAll(
    /\b(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=\s*(?:async\s*)?\([^)]*\)\s*=>[\s\S]{0,240}?(?:window\.)?lfT\s*\(/g,
  )) {
    aliases.add(m[1]);
  }
  return aliases;
}

function skippedByCallContext(src, index, aliases = null) {
  const before = src.slice(Math.max(0, index - 80), index);
  if (/console\.(log|warn|error|debug|info|trace)\s*\(\s*$/.test(before)) return true;
  if (/new\s+RegExp\s*\(\s*$/.test(before)) return true;
  const names = aliases || detectLfTAliases(src);
  if (names.size) {
    const alt = [...names]
      .map((n) => n.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
      .join("|");
    if (new RegExp(`(?:window\\.)?(?:${alt})\\s*\\(\\s*$`).test(before)) return true;
  }
  return false;
}

/**
 * Extract quoted / template-literal contents that contain Han characters.
 * Nested templates inside ${…} are extracted as their own entries (fixes
 * `` `…${cond?`删除 Bot`:''}` `` which a flat regex misses).
 * First arguments of lfT / detected aliases are skipped (locale SOURCE keys).
 */
export function extractQuotedStrings(src, aliases = null) {
  const aliasSet = aliases || detectLfTAliases(src);
  const found = [];
  let i = 0;
  while (i < src.length) {
    const c = src[i];
    if (c === "'" || c === '"') {
      if (skippedByCallContext(src, i, aliasSet)) {
        i = skipQuoted(src, i, c);
        continue;
      }
      const q = c;
      const start = i;
      i++;
      let raw = "";
      while (i < src.length) {
        const ch = src[i];
        if (ch === "\\") {
          raw += src[i] + (src[i + 1] || "");
          i += 2;
          continue;
        }
        if (ch === q) {
          i++;
          break;
        }
        raw += ch;
        i++;
      }
      const text = unescapeJs(raw);
      if (HAN.test(text)) found.push({ raw: text, index: start, kind: "quote" });
      continue;
    }
    if (c === "`") {
      if (skippedByCallContext(src, i, aliasSet)) {
        i = parseTemplateLiteral(src, i).end;
        continue;
      }
      const t = parseTemplateLiteral(src, i);
      const text = unescapeJs(t.raw);
      if (HAN.test(text)) found.push({ raw: text, index: t.index, kind: "template" });
      for (const n of t.nested) {
        const nt = unescapeJs(n.raw);
        if (HAN.test(nt)) found.push({ raw: nt, index: n.index, kind: "template" });
      }
      // Ternary / fallback string literals inside `${…}` (e.g. evolution-sop
      // `版本历史`/`选择版本回滚`, evolution drawer empty-state HTML).
      for (const q of t.quotes || []) {
        if (HAN.test(q.raw)) found.push({ raw: q.raw, index: q.index, kind: q.kind || "quote" });
      }
      i = t.end;
      continue;
    }
    i++;
  }
  return found;
}

/**
 * Chinese string pieces glued with + (e.g. '执行机器已离线…'+x).
 * Flat quote extraction already sees the literal; this tags concat context so
 * coverage treats the piece as a runtime fragment even when short.
 */
export function extractConcatHanPieces(src, aliases = null) {
  // Hand-rolled linear scanner. Regex forms like
  // /(['"](?:…)*汉(?:…)*\1)\s*\+/ backtrack catastrophically on long
  // Chinese literals that are NOT next to `+` (conversation fixtures).
  const found = [];
  const s = String(src || "");
  const aliasSet = aliases || detectLfTAliases(s);
  let i = 0;
  while (i < s.length) {
    const c = s[i];
    if (c === "/" && s[i + 1] === "/") {
      i += 2;
      while (i < s.length && s[i] !== "\n") i++;
      continue;
    }
    if (c === "/" && s[i + 1] === "*") {
      i += 2;
      while (i + 1 < s.length && !(s[i] === "*" && s[i + 1] === "/")) i++;
      i += 2;
      continue;
    }
    if (c === "`") {
      // Skip templates — concat pieces are quote-style in this codebase.
      i++;
      while (i < s.length) {
        if (s[i] === "\\") {
          i += 2;
          continue;
        }
        if (s[i] === "`") {
          i++;
          break;
        }
        i++;
      }
      continue;
    }
    if (c === "'" || c === '"') {
      const quote = c;
      const start = i;
      if (skippedByCallContext(s, start, aliasSet)) {
        i = skipQuoted(s, start, quote);
        continue;
      }
      i++;
      let raw = "";
      while (i < s.length) {
        if (s[i] === "\\") {
          raw += s[i] + (s[i + 1] || "");
          i += 2;
          continue;
        }
        if (s[i] === quote) {
          i++;
          break;
        }
        raw += s[i++];
      }
      const text = unescapeJs(raw);
      if (HAN.test(text)) {
        const after = s.slice(i, i + 8);
        const before = s.slice(Math.max(0, start - 8), start);
        if (/^\s*\+/.test(after) || /\+\s*$/.test(before)) {
          found.push({ raw: text, index: start, kind: "concat" });
        }
      }
      continue;
    }
    i++;
  }
  return found;
}

/**
 * Contiguous Han runs immediately next to a %s hole (optional whitespace).
 * Catches 云端池 / 台在线机器可用 that full-string printf covers while
 * patterns still mangle the bare run (云端→Cloud池). Does not pull every
 * mid-sentence Han span from long templates that merely contain a hole.
 */
export function extractHoleAdjacentHanRuns(text) {
  const s = String(text || "");
  if (!HAN.test(s) || !/%s/.test(s)) return [];
  const holes = (s.match(/%s/g) || []).length;
  // Simple printf labels only — skip long HTML templates with many holes.
  if (holes > 2 || s.length > 60) return [];
  const runs = new Set();
  // Two passes so overlapping before/after holes both match.
  for (const m of s.matchAll(/([\u3400-\u9fff]{2,})\s*%s/g)) runs.add(m[1]);
  for (const m of s.matchAll(/%s(?:\s|[·•→\-:：])*(?:[\u3400-\u9fff]{2,})/g)) {
    const han = m[0].match(/[\u3400-\u9fff]{2,}/);
    if (han) runs.add(han[0]);
  }
  return [...runs];
}

/**
 * Short Han runs inside mixed Latin+Han labels (e.g. Runner 有可用更新,
 * 删除 Bot). Long product-name prose (>80 chars) is skipped — those stay
 * covered by the whole-string dictionary entry.
 */
export function extractMixedScriptHanRuns(text) {
  const s = String(text || "").trim();
  if (!HAN.test(s) || !/[A-Za-z]{2,}/.test(s)) return [];
  // Labels with one product token (Runner 有可用更新 / 删除 Bot). Prose that
  // embeds SOP/API amid several Han spans stays covered by the whole string.
  if (s.length > 40) return [];
  const runs = s.match(/[\u3400-\u9fff]{2,16}/g) || [];
  if (runs.length !== 1) return [];
  if (runs[0] === s) return [];
  return runs;
}

/** All extra Han-run probes for one display piece (deduped). */
export function extractFragmentHanRuns(text) {
  return [
    ...new Set([
      ...extractHoleAdjacentHanRuns(text),
      ...extractMixedScriptHanRuns(text),
    ]),
  ];
}

export function looksLikeHtml(s) {
  return (
    /<[a-zA-Z][^>]*>/.test(s) &&
    (s.includes("</") ||
      /<[a-zA-Z][^>]*\/>/.test(s) ||
      new RegExp(`(?:${ATTR_NAMES}|class)\\s*=`).test(s))
  );
}

/** Pull display text + i18n attrs out of an HTML fragment. */
export function extractFromHtml(html) {
  const parts = [];
  const attrRe = new RegExp(
    `(?:${ATTR_NAMES})\\s*=\\s*(["'])([^"']*)\\1`,
    "gi",
  );
  let m;
  while ((m = attrRe.exec(html)) !== null) {
    if (HAN.test(m[2])) parts.push({ text: m[2], kind: "attr" });
  }
  const textRe = />([^<>]+)</g;
  while ((m = textRe.exec(html)) !== null) {
    const t = m[1]
      .replace(/&nbsp;/g, " ")
      .replace(/&lt;/g, "<")
      .replace(/&gt;/g, ">")
      .replace(/&amp;/g, "&")
      .replace(/&quot;/g, '"')
      .replace(/\s+/g, " ")
      .trim();
    if (HAN.test(t)) parts.push({ text: t, kind: "text" });
  }
  return parts;
}

/**
 * Split a JSX text body on `{…}` expression islands (brace-depth aware,
 * skipping quoted strings inside islands). Returns the literal text chunks
 * that sit outside expressions, in source order.
 *
 * A stray `}` at depth 0 (body began mid-expression because the previous
 * `<` belonged to JS, e.g. `{cond && <b>x</b>}`) discards the text before it —
 * that text is code, not a JSX text node. An unclosed `{` discards the tail.
 */
export function splitJsxTextChunks(body) {
  const chunks = [];
  let cur = "";
  let i = 0;
  while (i < body.length) {
    const c = body[i];
    if (c === "{") {
      chunks.push(cur);
      cur = "";
      let depth = 1;
      i++;
      while (i < body.length && depth > 0) {
        const ch = body[i];
        if (ch === "'" || ch === '"' || ch === "`") {
          i = skipQuoted(body, i, ch);
          continue;
        }
        if (ch === "{") depth++;
        else if (ch === "}") depth--;
        i++;
      }
      if (depth > 0) return chunks; // unclosed island: rest is expression code
      continue;
    }
    if (c === "}") {
      cur = ""; // stray close: preceding text was expression code
      i++;
      continue;
    }
    cur += c;
    i++;
  }
  chunks.push(cur);
  return chunks;
}

/**
 * JSX text nodes (attrs are already covered by quote extraction).
 * Matches `>body<` across newlines, splits on `{…}` islands, and emits each
 * Han-bearing text chunk (whitespace collapsed + trimmed) as kind "jsx".
 * Sentences interrupted by expressions yield one piece per contiguous run,
 * e.g. `前 {n} 行（共 {m} 行）。` → `前`, `行（共`, `行）。`.
 */
export function extractJsxText(src) {
  const parts = [];
  const re = />([^<]*)</g;
  let m;
  while ((m = re.exec(src)) !== null) {
    // `=>` arrow / `->`: body is JS, not JSX text.
    if (m.index > 0 && /[=-]/.test(src[m.index - 1])) {
      re.lastIndex = m.index + 1;
      continue;
    }
    const body = m[1];
    if (!HAN.test(body)) {
      re.lastIndex = m.index + 1 + body.length; // keep the closing `<` for the next match
      continue;
    }
    for (const chunk of splitJsxTextChunks(body)) {
      // A bare `>` is invalid in JSX text, so one inside a chunk is a leaked
      // tag/attr tail (`searchable={n > 4} … />`): keep only what follows it.
      const t = chunk
        .slice(chunk.lastIndexOf(">") + 1)
        .replace(/\s+/g, " ")
        .trim();
      if (t && HAN.test(t) && !looksLikeJsCode(t)) {
        parts.push({ text: t, index: m.index, kind: "jsx" });
      }
    }
    re.lastIndex = m.index + 1 + body.length;
  }
  return parts;
}

/** Heuristic: text chunk is leaked JS (comparison/ternary/call tail), not JSX copy. */
function looksLikeJsCode(t) {
  return (
    /[;`]/.test(t) ||
    /=>|&&|\|\|/.test(t) ||
    /^[)\]},:?]/.test(t) ||
    /\s[?:]\s/.test(t)
  );
}

/**
 * Normalize template interpolations / printf-style holes for dict lookup.
 */
export function normalizePlaceholders(text) {
  return text
    .replace(/\$\{[^}]+\}/g, "%s")
    .replace(/\{\{[^{}]+\}\}/g, "%s")
    .replace(/\{[^{}]+\}/g, "%s");
}

/**
 * Build a translator that mirrors web/i18n.js (exact → fragments → patterns).
 */
/** Representative fills for label-like ${…} holes when probing runtime coverage. */
export const INTERP_SAMPLES = [
  "规则",
  "技能",
  "沙箱",
  "资产",
  "Skill",
  "MCP",
  "SOP",
];

/**
 * True when a ${…} expression interpolates an asset kind/label.
 * Bare `label` only counts in delete/create confirm templates (assets.js),
 * not machine/CLI pickers (`执行机器：${label}` / `启用 ${label}`).
 */
export function isLabelExpr(expr, raw = "") {
  const e = String(expr || "");
  if (
    /^\s*escapeHTML\s*\(\s*kind\s*\)\s*$/.test(e) ||
    /^\s*kind\s*$/.test(e) ||
    /assetKindLabel\s*\(/.test(e)
  ) {
    return true;
  }
  if (/^\s*label\s*$/.test(e)) {
    return /删除|确认删除|已删除|新建|创建/.test(String(raw || ""));
  }
  return false;
}

/**
 * Only probe sample fills when the template interpolates a display label
 * (e.g. escapeHTML(kind) / assetKindLabel / label), not ids, counts, or control flow.
 */
export function shouldSampleExpand(raw, normalized) {
  if (!raw || !normalized || !/%s/.test(normalized)) return false;
  if (!/\$\{/.test(raw)) return false;
  const exprs = [...String(raw).matchAll(/\$\{([^}]+)\}/g)].map((m) => m[1]);
  if (!exprs.length) return false;
  return exprs.some((e) => isLabelExpr(e, raw));
}

/**
 * Expand ${a?b:c} ternaries whose branches are Chinese string literals into
 * separate templates (e.g. 共享/本项目 + kind → 本项目规则).
 */
export function expandChineseTernaries(raw) {
  const s = String(raw || "");
  const re = /\$\{([^}]*['"][^'"]*[\u3400-\u9fff][^'"]*['"][^}]*)\}/;
  const m = s.match(re);
  if (!m) return [s];
  const branches = [
    ...m[1].matchAll(/'([^']*)'|"([^"]*)"/g),
  ]
    .map((x) => x[1] || x[2])
    .filter((b) => b && HAN.test(b));
  if (branches.length < 2) return [s];
  return branches.flatMap((b) => expandChineseTernaries(s.replace(m[0], b)));
}

/**
 * Fill label-like ${…} with INTERP_SAMPLES; name-like holes → Foo; others → "".
 * Multi-hole templates only expand label holes (review: probe each label hole).
 */
export function sampleFilledTemplates(raw) {
  const normalized = normalizePlaceholders(raw);
  if (!shouldSampleExpand(raw, normalized)) return [];
  const variants = expandChineseTernaries(raw);
  const out = [];
  for (const variant of variants) {
    for (const fill of INTERP_SAMPLES) {
      const filled = String(variant).replace(/\$\{([^}]+)\}/g, (_, expr) => {
        if (isLabelExpr(expr, variant)) return fill;
        // Name / search query holes → Foo so 「%s」 samples stay realistic.
        if (/\.name\b|copy\.page|\bquery\b|assetQuery|trim\(/.test(expr)) {
          return "Foo";
        }
        // assets.js aria go prefix (查看/编辑) — use one representative.
        if (/^\s*go\s*$/.test(expr)) return "查看";
        return "";
      });
      if (HAN.test(filled)) out.push(filled);
    }
  }
  return [...new Set(out)];
}

/**
 * True when ${…} is decorative chrome (icon / spinner / glyph) that becomes a
 * separate DOM node at runtime — the following Chinese is a bare text node.
 */
export function isIconChromeExpr(expr) {
  const e = String(expr || "").trim();
  // ${botIcon(...)} / ${huiIcon(...)} / ${flowPalette.icon(...)} / ${ic(...)}
  // become a separate DOM node; following Han is a bare text node at runtime.
  const m = e.match(/^(?:[\w$]+\.)*([\w$]+)\s*\(/);
  if (!m) return false;
  const name = m[1];
  if (name === "ic" || name === "icon") return true;
  return /(?:Icon|Spinner|Glyph|Lamp)$/.test(name);
}

/**
 * Empty-fill icon/spinner/glyph holes so coverage sees the runtime bare text
 * (e.g. ${huiIcon('lock')}只读… → 只读…).
 */
export function emptyFillIconChrome(raw) {
  const s = String(raw || "");
  if (!/\$\{/.test(s)) return s;
  return s.replace(/\$\{([^}]+)\}/g, (full, expr) =>
    isIconChromeExpr(expr) ? "" : full,
  );
}

/**
 * Probe fills for an already-normalized piece containing %s.
 * Single-hole: INTERP_SAMPLES. Multi-hole pieces are handled via
 * sampleFilledTemplates on the raw template instead (avoids 规则创建规则).
 * When opts.iconPrefix: leading `%s`+Han gets empty fill only (bare runtime
 * text after huiIcon/spinner) — never INTERP_SAMPLES (avoids 规则访问密钥…).
 */
export function sampleFillsForPiece(piece, opts = {}) {
  const text = String(piece || "");
  const holes = (text.match(/%s/g) || []).length;
  if (holes !== 1) return [];
  if (opts.iconPrefix) {
    // Glued `%s`+Han only (e.g. huiIcon()只读). Spaced `${icon} 打开…` /
    // number holes (`${n} 个…`) are handled by emptyFillIconChrome on the
    // raw template — never INTERP_SAMPLES under iconPrefix.
    if (/^%s[\u3400-\u9fff]/.test(text)) {
      return [text.replace(/^%s/, "")];
    }
    return [];
  }
  return INTERP_SAMPLES.map((fill) => text.replace(/%s/g, fill));
}

export function createTranslator(dict) {
  const escape = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  // Mirror web/i18n.js: ≥3 Han, or any Han mixed with Latin (省 Token).
  const fragments = Object.keys(dict)
    .filter((k) => {
      const han = (k.match(/[\u3400-\u9fff]/g) || []).length;
      if (han < 1) return false;
      if (han < 3 && !/[A-Za-z]/.test(k)) return false;
      const val = dict[k];
      return typeof val === "string" && val.length && !HAN_CHARS.test(val);
    })
    .sort((a, b) => b.length - a.length);
  const fragmentREs = [];
  const CHUNK = 200;
  for (let i = 0; i < fragments.length; i += CHUNK) {
    const chunk = fragments.slice(i, i + CHUNK);
    fragmentREs.push(
      new RegExp(
        `(?<![\\u3400-\\u9fff])(?:${chunk.map(escape).join("|")})(?![\\u3400-\\u9fff])`,
        "g",
      ),
    );
  }
  const printfKeys = Object.keys(dict)
    .filter((k) => {
      if (!k.includes("%s")) return false;
      const val = dict[k];
      if (typeof val !== "string" || !val || HAN_CHARS.test(val)) return false;
      const lit = k.replace(/%s/g, "");
      const han = (lit.match(/[\u3400-\u9fff]/g) || []).length;
      if (han >= 2) return true;
      if (han >= 1 && lit.trim().length >= 2) return true;
      return /[A-Za-z]{2,}/.test(lit) && lit.trim().length >= 3;
    })
    .sort((a, b) => b.length - a.length || a.split("%s").length - b.split("%s").length);
  const printfPatterns = printfKeys.map((k) => {
    const parts = k.split("%s");
    let reSrc = "^";
    for (let i = 0; i < parts.length; i++) {
      reSrc += escape(parts[i]);
      if (i < parts.length - 1) reSrc += "([\\s\\S]+?)";
    }
    reSrc += "$";
    return { re: new RegExp(reSrc), key: k };
  });
  function translateSlot(slot) {
    const trimmed = slot && String(slot).trim();
    if (
      trimmed &&
      Object.prototype.hasOwnProperty.call(dict, trimmed) &&
      dict[trimmed] &&
      !HAN_CHARS.test(dict[trimmed])
    ) {
      return String(slot).replace(trimmed, dict[trimmed]);
    }
    return slot;
  }
  function applyPrintf(text) {
    const trimmed = text.trim();
    for (const { re, key } of printfPatterns) {
      const m = trimmed.match(re);
      if (!m) continue;
      // Mirror web/i18n.js: reject greedy short %s后缀, but allow Han slots when
      // the key has ≥3 fixed Han literals (evolution …（当前：%s）).
      const litHan = ((key.replace(/%s/g, "")).match(/[\u3400-\u9fff]/g) || []).length;
      const slots = m.slice(1);
      if (
        litHan < 3 &&
        slots.some((slot) => {
          const t = String(slot || "").trim();
          if (!t || !HAN_CHARS.test(t)) return false;
          if (
            Object.prototype.hasOwnProperty.call(dict, t) &&
            dict[t] &&
            !HAN_CHARS.test(dict[t])
          ) {
            return false;
          }
          return (t.match(/[\u3400-\u9fff]/g) || []).length >= 1;
        })
      ) {
        continue;
      }
      let i = 1;
      const filled = dict[key].replace(/%s/g, () => translateSlot(m[i++]));
      return text.replace(trimmed, filled);
    }
    return text;
  }
  const level = { 高: "Cao", 中: "Trung bình", 低: "Thấp" };
  const patterns = [
    [/第\s*(\d+)\s*步[，,]\s*共\s*(\d+)\s*步/g, "Bước $1/$2"],
    [/第\s*(\d+)\s*步(?![\u3400-\u9fff])/g, "Bước $1"],
    [/第\s*(\d+)\s*(?:阶段|Stage)/g, "Giai đoạn $1"],
    [
      /阶段\s*(\d+)(?:\s*\/\s*(\d+))?/g,
      (_, a, b) => (b ? `Giai đoạn ${a}/${b}` : `Giai đoạn ${a}`),
    ],
    [/第\s*(\d+)\s*(?:轮|Round)/g, "Vòng $1"],
    [/ · (高|中|低) · /g, (_, p) => ` · ${level[p]} · `],
    [/入\s*(\d+)\s*\/\s*出\s*(\d+)/g, "Vào $1 / Ra $2"],
    [/(\d{4})年(\d{1,2})月/g, (_, y, m) => `Thg ${m} ${y}`],
    [/(^|[^\d])(\d{1,2})月(?![\u3400-\u9fff])/g, "$1Thg $2"],
    [/共\s*(\d+)/g, "Tổng $1"],
    [/更新于/g, "cập nhật lúc"],
    [/近\s*(\d+)\s*天/g, "Gần $1 ngày"],
    [/最近\s*(\d+)\s*天/g, "$1 ngày gần đây"],
    [/成功率/g, "Tỷ lệ thành công"],
    [/累计/g, "Tổng"],
    [/(\d+)\s*人(?![\u3400-\u9fff])/g, "$1 người"],
    [/(\d+)\s*单(?![\u3400-\u9fff])/g, "$1 yêu cầu"],
    [/(^|[\s·])成功\s+(\d+)/g, "$1Thành công $2"],
    [/(^|[\s·])失败\s+(\d+)/g, "$1Thất bại $2"],
    [/于\s+(\d{1,2}:\d{2})/g, "lúc $1"],
    [/默认[:：]\s*/g, "Mặc định: "],
    [/创建\s+/g, "Tạo "],
    [/LoopForge 云端/g, "LoopForge Cloud"],
    [/云端/g, "Cloud"],
    [/停下(?=[\u3400-\u9fffA-Za-zÀ-ỹ])/g, "Dừng "],
    [/^停下$/g, "Dừng"],
    [/并归档/g, " và lưu trữ"],
    [/按\s*(?=SOP|PR|MR)/g, "Theo "],
    [/(\d+(?:\.\d+)?)\s*分钟前/g, "$1 phút trước"],
    [/(\d+(?:\.\d+)?)\s*小时前/g, "$1 giờ trước"],
    [/(\d+(?:\.\d+)?)\s*天前/g, "$1 ngày trước"],
    [/(\d+(?:\.\d+)?)\s*秒前/g, "$1 giây trước"],
    [/(\d+(?:\.\d+)?)\s*分钟(?![\u3400-\u9fff])/g, "$1 phút"],
    [/(\d+(?:\.\d+)?)\s*小时(?![\u3400-\u9fff])/g, "$1 giờ"],
    [/(\d+(?:\.\d+)?)\s*秒(?![\u3400-\u9fff])/g, "$1 giây"],
    [
      /(\d+(?:\.\d+)?)\s*分\s+(\d+(?:\.\d+)?)\s*秒(?![\u3400-\u9fff])/g,
      "$1 phút $2 giây",
    ],
    [/(\d+(?:\.\d+)?)\s*分(?![\u3400-\u9fff钟])/g, "$1 điểm"],
    [/(^|[\s·（(])刚刚(?![\u3400-\u9fff])/g, "$1Vừa xong"],
    [/(^|[\s·])尚未(?![\u3400-\u9fff])/g, "$1Chưa"],
    [/（等待\s*([^）]+)）/g, "(chờ $1)"],
    [/\(等待\s*([^)]+)\)/g, "(chờ $1)"],
    [/等待(?=\s*[\d])/g, "chờ"],
    [/执行(?=\s*[\d.])/g, "Chạy"],
    [/端到端(?=\s*[\d.])/g, "Đầu cuối"],
    [/已占\s*(\d+)\s*\/\s*(\d+)/g, "Đã dùng $1 / $2"],
    [/(^|[\s·])不限(?![\u3400-\u9fff])/g, "$1Không giới hạn"],
    [/并行\s*(\d+)/g, "song song $1"],
    [/^[？?]+/, ""],
    [
      /(\d+(?:\.\d+)?)\s*(次|步|个|台|条)(?![\u3400-\u9fff])/g,
      (_, n) => n,
    ],
  ];

  function translate(text) {
    if (!text || !HAN.test(text)) return text;
    const cleaned = text.replace(/^[？?]+/, "");
    const trimmed = cleaned.trim();
    let out;
    if (
      Object.prototype.hasOwnProperty.call(dict, trimmed) &&
      dict[trimmed] &&
      !HAN_CHARS.test(dict[trimmed])
    ) {
      out = cleaned.replace(trimmed, dict[trimmed]);
    } else {
      out = applyPrintf(cleaned);
    }
    if (HAN.test(out)) {
      for (const re of fragmentREs) {
        out = out.replace(re, (match) => {
          const rep = dict[match];
          return typeof rep === "string" ? rep : match;
        });
      }
      for (const [re, rep] of patterns) out = out.replace(re, rep);
    }
    return out;
  }

  return { translate, fragmentCount: fragments.length, printfCount: printfKeys.length };
}

/**
 * Heuristic: source slice is JS/CSS/selector plumbing, not a user-visible string.
 * Coverage should not require dictionary entries for these.
 */
export function isNonDisplaySource(text) {
  const t = String(text || "");
  if (!t) return true;
  // CSS / query selectors kept as machine strings.
  if (/^[a-z]+(\[[^\]]*\])+$/i.test(t)) return true;
  if (/\[[a-z-]+=/.test(t) && /\]/.test(t) && t.length < 80 && !/\s/.test(t.replace(/\[[^\]]*\]/g, ""))) {
    return true;
  }
  // Obvious JS / TS fragments pulled from broken template extraction.
  if (
    /\b(?:function|const|let|var|return|export|import|await|async|class)\b/.test(t) &&
    /[{};=]/.test(t)
  ) {
    return true;
  }
  if (/\b(?:querySelector|addEventListener|createElement|innerHTML|classList|textContent|className)\b/.test(t)) {
    return true;
  }
  // Nested-template / JSX slices that still contain JS punctuation soup.
  if (/\|\|['"`]/.test(t) && /[)\]}]/.test(t)) return true;
  if (/\)\s*\[\s*[a-zA-Z_]/.test(t)) return true; // %s)[item.sourceType]
  if (/\.replace\s*\(/.test(t) || /\.length\s*\}/.test(t)) return true;
  if (/^[\s?`;>{"']/.test(t) && /\$\{|<\/?[a-z]|className|data-mode|button type/i.test(t)) {
    return true;
  }
  if (/<\/[a-z]+>/i.test(t) && /\$\{|className|button type|option value/i.test(t)) return true;
  if (/^<option\b/i.test(t) || /^">/.test(t)) return true;
  // Mostly code with a tiny Chinese stub (e.g. default string inside a function).
  const han = (t.match(/[\u3400-\u9fff]/g) || []).length;
  if (han > 0 && han / t.length < 0.08 && /[{};()=>]/.test(t) && t.length > 80) {
    return true;
  }
  // Regex bodies / selector fragments / HTML attribute stubs.
  if (/^\^/.test(t) || (/\\s|\\d|\\w/.test(t) && /[|*+?]/.test(t))) return true;
  if (/\[(?:aria-label|data-[\w-]+)=/.test(t)) return true;
  if (/^placeholder=/.test(t) || /<\/?[a-z]+[\s>]/i.test(t) && /\$\{/.test(t)) return true;
  if (/\[language\]/.test(t) || (/\|\|/.test(t) && /%s/.test(t) && t.length < 40)) return true;
  // Broken template tails / HTML stubs from incomplete extractions.
  if (/\$\{[a-zA-Z_][\w.]*\??$/.test(t)) return true;
  if (/\$\{[a-zA-Z_][\w.]*\($/.test(t)) return true; // ${cum(
  if (/\.map\s*\(\s*[a-zA-Z_]\w*\s*=>\s*$/.test(t)) return true;
  if (/^[:'),}\s]/.test(t) && /\$\{|paRow|references\.map/.test(t)) return true;
  if (/^: label\}/.test(t)) return true;
  if (/\$\{/.test(t) && /[\(\{]\s*$/.test(t)) return true;
  // obsDeliveryMatches(it,id)).length} 单 — expression bleed
  if (/^[a-zA-Z_$][\w$]*\s*\(/.test(t) && /\)\s*[.}]/.test(t)) return true;
  return false;
}

/**
 * True when fragment/pattern rewrite partially ate the string (Cloud池,
 * 点击 Xóa, 有可用 Cập nhật). Untouched Chinese alone is NOT enough to pass
 * for han-run probes — see isFullyTranslated parent-proof rules.
 */
export function isPartialMangle(text, translate) {
  if (!text || !HAN.test(text)) return false;
  const direct = translate(text);
  if (!HAN.test(direct)) return false;
  const trimmed = String(text).trim();
  if (direct === text || direct === trimmed) return false;
  return true;
}

const ALLOWLIST_HAN_RUN_SET = new Set(
  ALLOWLIST_HAN_RUNS.map((a) => String(a.text || "").trim()).filter(Boolean),
);

/**
 * Coverage check against a translator (prefer createRuntimeTranslator().translate
 * so results match Chrome).
 *
 * Root-cause #2: do NOT treat untouched Chinese as covered for `*-han-run`
 * probes just because a sibling printf key like `近几次灰度数据%s` exists —
 * the real DOM text node is often the bare run without the hole.
 *
 * Round 5: parent-proof is ONLY accepted when the bare run is on
 * ALLOWLIST_HAN_RUNS (explicit reason + filled parent sample). Otherwise every
 * *-han-run must translate clean under real lfTranslate on its own.
 */
export function isFullyTranslated(text, translate, opts = {}) {
  if (!text || !HAN.test(text)) return true;
  if (ALLOWLIST_SET.has(text.trim())) return true;
  if (isNonDisplaySource(text)) return true;
  const direct = translate(text);
  if (!HAN.test(direct)) return true;
  // Placeholder-normalized variant (dynamic templates / printf keys).
  // Do not accept a collapse of ternary/expression chrome to a bare `%s`
  // (e.g. `${open?'收起':'编辑'}` → `%s`) — that is not a real DOM string;
  // branch literals must be extracted and checked on their own.
  const normalized = normalizePlaceholders(text);
  if (normalized !== text) {
    const lit = normalized.replace(/%s/g, "");
    if (lit.trim() !== "" && !HAN.test(translate(normalized))) return true;
  }
  // Han-run substring probes: require own translation, unless explicitly
  // allowlisted with a filled (no-%s) parent that still translates clean.
  if (opts.hanRunOnly) {
    if (isPartialMangle(text, translate)) return false;
    const needle = String(text).trim();
    if (!ALLOWLIST_HAN_RUN_SET.has(needle)) return false;
    const parents = opts.parentTexts || [];
    for (const parent of parents) {
      if (!parent || !HAN.test(parent)) continue;
      if (/%s/.test(parent)) continue;
      if (!String(parent).includes(needle)) continue;
      if (!HAN.test(translate(parent))) return true;
    }
    return false;
  }
  // Do NOT strip %s then translate the leftover stub (创建%s → 创建 → Tạo).
  // That falsely marks templates covered while runtime 创建规则 stays Chinese.
  // Sample fills from extractDisplayStrings catch the runtime shapes instead.
  return false;
}

/**
 * Only `*-han-run` probes are substrings of a longer parent string (parent
 * printf key covers untouched Chinese). Everything else — quote/template
 * literals, JSX text (`jsx`) and concat pieces (`concat`) — is bare UI text at
 * runtime and gets the full translation check.
 */
export function isHanRunKind(kind) {
  return /(^|-)han-run$/.test(String(kind || ""));
}

function lineOf(src, index) {
  return src.slice(0, Math.max(0, index)).split("\n").length;
}

/**
 * Collect display candidates from one source file.
 */
export function extractDisplayStrings(src, { isHtml = false, isJsx = false } = {}) {
  const cleaned = stripComments(src, isHtml);
  const aliases = detectLfTAliases(cleaned);
  const out = [];
  const push = (text, index, kind) => {
    const t = String(text || "").trim();
    if (!t || !HAN.test(t)) return;
    out.push({ text: t, index, kind });
  };

  if (isHtml) {
    for (const p of extractFromHtml(cleaned)) {
      push(p.text, cleaned.indexOf(p.text), `html-${p.kind}`);
    }
  }

  for (const { raw, index, kind } of extractConcatHanPieces(cleaned, aliases)) {
    push(raw, index, kind);
    for (const run of extractFragmentHanRuns(raw)) {
      push(run, index, "concat-han-run");
    }
  }

  for (const { raw, index, kind } of extractQuotedStrings(cleaned, aliases)) {
    let text = raw;
    if (kind === "template") text = normalizePlaceholders(raw);
    const sample = kind === "template" && shouldSampleExpand(raw, text);
    const hasIconChrome =
      kind === "template" &&
      [...String(raw).matchAll(/\$\{([^}]+)\}/g)].some((m) =>
        isIconChromeExpr(m[1]),
      );
    if (looksLikeHtml(text)) {
      for (const p of extractFromHtml(text)) {
        // Ternary chrome inside a text node (`${open?'收起':'编辑'}`) is never
        // the DOM string — emit the Chinese branch literals instead, and skip
        // pushing the raw `${…?…:…}` expression as a display candidate.
        const ternaryBranches = expandChineseTernaries(p.text).filter(
          (branch) =>
            branch !== p.text && HAN.test(branch) && !/\$\{/.test(branch),
        );
        if (ternaryBranches.length) {
          for (const branch of ternaryBranches) {
            push(branch.trim(), index, `html-in-js-${p.kind}`);
            for (const run of extractFragmentHanRuns(branch)) {
              push(run, index, `html-in-js-${p.kind}-han-run`);
            }
          }
        } else {
          push(p.text, index, `html-in-js-${p.kind}`);
          for (const run of extractFragmentHanRuns(p.text)) {
            push(run, index, `html-in-js-${p.kind}-han-run`);
          }
        }
        // Single-%s pieces still get local sample fills (labels).
        if (sample) {
          for (const filled of sampleFillsForPiece(p.text)) {
            push(filled, index, `html-in-js-${p.kind}-sample`);
          }
        } else if (hasIconChrome) {
          // Icon/spinner prefix: empty-fill only (runtime bare Chinese).
          for (const filled of sampleFillsForPiece(p.text, { iconPrefix: true })) {
            push(filled, index, `html-in-js-${p.kind}-icon-empty`);
          }
        }
      }
    } else {
      push(text, index, kind);
      for (const run of extractFragmentHanRuns(text)) {
        push(run, index, `${kind}-han-run`);
      }
      // Attr-only JS literals (e.g. ' title="请在…API Key"') are not looksLikeHtml
      // but runtime sets the bare DOM value — extract and check that too.
      const attrProbe = new RegExp(`(?:${ATTR_NAMES})\\s*=`);
      if (attrProbe.test(raw) || attrProbe.test(text)) {
        for (const p of extractFromHtml(raw)) {
          push(p.text, index, `js-attr-${p.kind}`);
          for (const run of extractFragmentHanRuns(p.text)) {
            push(run, index, `js-attr-${p.kind}-han-run`);
          }
        }
      }
      if (sample) {
        for (const filled of sampleFillsForPiece(text)) {
          push(filled, index, `${kind}-sample`);
        }
      } else if (hasIconChrome) {
        for (const filled of sampleFillsForPiece(text, { iconPrefix: true })) {
          push(filled, index, `${kind}-icon-empty`);
        }
      }
    }
    // Label-aware raw expansion (multi-hole + Chinese ternaries → runtime shapes).
    if (sample) {
      for (const filledRaw of sampleFilledTemplates(raw)) {
        const filledText = normalizePlaceholders(filledRaw);
        if (looksLikeHtml(filledText) || looksLikeHtml(filledRaw)) {
          for (const p of extractFromHtml(filledText)) {
            push(p.text, index, `html-in-js-sample`);
            for (const run of extractFragmentHanRuns(p.text)) {
              push(run, index, `html-in-js-sample-han-run`);
            }
          }
        } else {
          push(filledText, index, `${kind}-sample`);
          for (const run of extractFragmentHanRuns(filledText)) {
            push(run, index, `${kind}-sample-han-run`);
          }
        }
      }
    }
    // Icon/spinner/glyph → empty fill so bare Chinese after chrome is checked.
    if (hasIconChrome) {
      const emptiedRaw = emptyFillIconChrome(raw);
      const emptiedText = normalizePlaceholders(emptiedRaw);
      if (looksLikeHtml(emptiedText) || looksLikeHtml(emptiedRaw)) {
        for (const p of extractFromHtml(emptiedText)) {
          push(p.text, index, `html-in-js-icon-empty`);
          for (const run of extractFragmentHanRuns(p.text)) {
            push(run, index, `html-in-js-icon-empty-han-run`);
          }
        }
      } else if (emptiedText !== text) {
        push(emptiedText, index, `template-icon-empty`);
        for (const run of extractFragmentHanRuns(emptiedText)) {
          push(run, index, `template-icon-empty-han-run`);
        }
      }
    }
  }

  if (isJsx) {
    for (const p of extractJsxText(cleaned)) {
      push(p.text, p.index, "jsx");
    }
  }

  return out;
}

/**
 * Simulate parts.push(`…`) … parts.join(' · ') so coverage sees the joined
 * runtime string as well as each Han piece (runner load line, SOP meta, …).
 */
export function extractJoinSimulations(src) {
  const found = [];
  // Do not \s* after the quote — that would eat the leading space of ' · '.
  const joinRe = /\.join\(\s*(['"`])( · | ·|· |\s*·\s*)\1\s*\)/g;
  let m;
  while ((m = joinRe.exec(src)) !== null) {
    const sep = m[2].includes("·") ? " · " : m[2];
    const windowStart = Math.max(0, m.index - 500);
    const window = src.slice(windowStart, m.index);
    // Only runner-load style: parts.push(…) with 运行中 / 已占 / 不限.
    if (!/\.push\s*\(/.test(window)) continue;
    if (!/运行中|已占|不限/.test(window)) continue;
    const nearby = [];
    const litRe =
      /`((?:\\`|[^`])*)`|'((?:\\'|[^'])*)'|"((?:\\"|[^"])*)"/g;
    let lit;
    while ((lit = litRe.exec(window)) !== null) {
      const raw = unescapeJs(lit[1] || lit[2] || lit[3] || "");
      if (!HAN.test(raw)) continue;
      const norm = normalizePlaceholders(raw);
      // After ${…}→%s, runner pieces are short; skip HTML/prose.
      if (norm.length > 40 || /<[a-zA-Z]/.test(raw)) continue;
      if (!/运行中|已占|不限|排队|云端池/.test(norm)) continue;
      nearby.push({ raw, index: windowStart + lit.index });
    }
    if (nearby.length < 2) continue;
    const byNorm = nearby.map((p) => ({
      ...p,
      norm: normalizePlaceholders(p.raw),
    }));
    const occupied = byNorm.find((p) => /已占/.test(p.norm));
    const unlimited = byNorm.find((p) => p.norm === "不限");
    const running = byNorm.find((p) => /运行中/.test(p.norm));
    const variants = [];
    if (running && occupied) variants.push([running.norm, occupied.norm]);
    if (running && unlimited) variants.push([running.norm, unlimited.norm]);
    if (!variants.length) continue;
    for (const pieces of variants) {
      const joined = pieces.join(sep);
      if (HAN.test(joined)) {
        found.push({ raw: joined, index: m.index, kind: "join-sim", pieces });
      }
    }
    for (const p of byNorm) {
      found.push({ raw: p.norm, index: p.index, kind: "join-piece" });
    }
  }
  return found;
}

/** Fixed engine/activity phrases that must translate at render time. */
export const ENGINE_LOG_FIXTURES = [
  "Bash 完成",
  "Edit 完成",
  "Read 完成",
  "Glob 完成",
  // Tool completion with detail (internal/runtime protocol_tools.go,
  // internal/observability hooks.go: label + " 完成: " + detail).
  'UpdateTodos 完成: {"x":1}',
  "GetMcpTools 完成: []",
  "执行器退出 0",
  "执行器失败：timeout",
  "收到 Agent 节点终态：pass",
  "产物契约校验通过",
  "子 LOOP 已启动",
  "正在执行子 LOOP child-1",
  "Python 脚本执行成功 · 12 ms · 输出 34 bytes",
  "Python 脚本执行失败 boom",
  "未调用 submit_gate_result",
  "等待人工确认",
  "创建需求",
  "触发 SOP",
  "工作区已回收；有保存的快照时可按需恢复，空闲 1 小时后再次回收",
  "运行中 0 · 已占 7 / 10",
  "运行中 0 · 不限",
  "18 分",
  "（等待 15.6m）",
  "· 刚刚",
];

/**
 * Go-sourced #/evolution chrome that the UI renders via lfTranslate.
 * Includes TrimEvoText-truncated shapes (… suffix) for fixed engine errors.
 */
export const EVOLUTION_GO_FIXTURES = [
  "最近 1 次 · 一次成功，未发现异常",
  "最近 1 次 · 返工后成功",
  "最近 1 次 · 运行失败",
  "最近 1 次 · 进行中",
  "最近 1 次 · SOP 检测发现效率问题",
  "最近 1 次 · SOP 轨迹效率异常",
  "最近 1 次 · 节点打回返工、节点执行失败",
  "上次优化失败 · 样本 run-x 不可回放：当前仅支持未绑定代码仓库的历史回放，Git / MR 流程暂不支持",
  "上次优化失败 · 样本 run-x 不可回放：当前仅支持未绑定代码仓库的历史回放，Git / …",
];

/**
 * Scan Go sources for fixed user-visible engine/activity/operation strings.
 */
export function listGoDisplayFiles(repo = REPO) {
  const roots = [
    "internal/engine",
    "internal/httpapi",
    "internal/notification",
    "internal/evolution",
  ];
  const out = [];
  for (const root of roots) {
    walk(join(repo, root), (p) => p.endsWith(".go") && !p.endsWith("_test.go"), out);
  }
  return out.sort();
}

export function extractGoDisplayStrings(src) {
  const found = [];
  // Double-quoted Go strings with Han (skip raw `…` templates that are SQL/prompts).
  const re = /"((?:\\.|[^"\\])*)"/g;
  let m;
  while ((m = re.exec(src)) !== null) {
    const before = src.slice(Math.max(0, m.index - 40), m.index);
    if (/^\s*\/\//m.test(before.split("\n").pop() || "")) continue;
    const text = m[1]
      .replace(/\\n/g, "\n")
      .replace(/\\t/g, "\t")
      .replace(/\\"/g, '"')
      .replace(/\\\\/g, "\\");
    if (!HAN.test(text)) continue;
    // Skip long prompts / system instructions.
    if (text.length > 180) continue;
    if (/你是 |请根据|不要 |必须 |当前是|用户要/.test(text)) continue;
    found.push({ raw: text, index: m.index, kind: "go-string" });
  }
  return found;
}

/**
 * Scan repo and return uncovered Chinese display strings.
 * Uses real web/i18n.js (lfTranslate) by default so coverage matches runtime.
 */
export function findMissing(options = {}) {
  const repo = options.repo || REPO;
  const lang = normalizeCoverageLang(options.lang);
  const meta = dictMetaForLang(lang);
  const dict =
    options.dict ||
    loadDict(`web/${meta.file}`, meta.global);
  // Prefer real runtime translator; allow inject for unit tests with tiny dicts.
  let translate;
  if (typeof options.translate === "function") {
    translate = options.translate;
  } else if (options.useSimulator) {
    translate = createTranslator(dict).translate;
  } else {
    try {
      translate = createRuntimeTranslator({
        repo,
        lang,
        dict: options.dict || undefined,
      }).translate;
    } catch {
      translate = createTranslator(dict).translate;
    }
  }
  const files = options.files || listSourceFiles(repo);
  const missing = [];
  const seen = new Set();

  const pushMissing = (rel, src, c, parentTexts = []) => {
    if (
      isFullyTranslated(c.text, translate, {
        hanRunOnly: isHanRunKind(c.kind),
        parentTexts,
      })
    ) {
      return;
    }
    const key = c.text;
    if (seen.has(key)) return;
    seen.add(key);
    missing.push({
      file: rel,
      line: lineOf(src, c.index || 0),
      text: c.text,
      kind: c.kind,
    });
  };

  for (const file of files) {
    const rel = relative(repo, file).replace(/\\/g, "/");
    if (isPathAllowlisted(rel)) continue;
    let src;
    try {
      src = readFileSync(file, "utf8");
    } catch {
      continue;
    }
    const isHtml = file.endsWith(".html");
    const isJsx = /\.jsx$/.test(file);
    const candidates = extractDisplayStrings(src, { isHtml, isJsx });
    // Group by index so han-run probes can prove a sibling parent string
    // (same literal) translates clean under runtime.
    const byIndex = new Map();
    for (const c of candidates) {
      const k = c.index || 0;
      if (!byIndex.has(k)) byIndex.set(k, []);
      byIndex.get(k).push(c);
    }
    for (const c of candidates) {
      const siblings = byIndex.get(c.index || 0) || [];
      const parents = siblings
        .filter((s) => s !== c && !isHanRunKind(s.kind))
        .map((s) => s.text);
      pushMissing(rel, src, c, parents);
    }
    if (!isHtml) {
      for (const j of extractJoinSimulations(stripComments(src))) {
        // Piece alone + joined Chinese must both translate cleanly.
        pushMissing(rel, src, { text: j.raw, index: j.index, kind: j.kind });
        if (j.pieces) {
          const pieceOut = j.pieces.map((p) => translate(normalizePlaceholders(p)));
          const joinedOut = pieceOut.join(" · ");
          if (HAN.test(joinedOut)) {
            // Report the Chinese join (not the mangled mix) so the fix is clear.
            pushMissing(rel, src, {
              text: j.pieces.join(" · "),
              index: j.index,
              kind: "join-sim-runtime",
            });
          }
        }
      }
    }
  }

  // Go fixed engine/activity phrases: only the known set (not every Chinese error).
  if (options.scanGo !== false) {
    const goNeedles = [
      "Bash 完成",
      "Edit 完成",
      "Read 完成",
      "Glob 完成",
      "执行器退出 0",
      "执行器退出 ",
      "执行器失败：",
      "收到 Agent 节点终态：",
      "产物契约校验通过",
      "子 LOOP 已启动",
      "正在执行子 LOOP ",
      "Python 脚本执行成功",
      "Python 脚本执行失败",
      "未调用 submit_gate_result",
      "等待人工确认",
      "工作区已回收；有保存的快照时可按需恢复，空闲 1 小时后再次回收",
      "工具完成",
      "SOP 不存在",
      // Evolution #/evolution chrome (sop_metrics / evolution_sop / evolution_jobs).
      "最近 1 次 · ",
      "最近 1 次 · 一次成功，未发现异常",
      "最近 1 次 · 返工后成功",
      "最近 1 次 · 运行失败",
      "最近 1 次 · 进行中",
      "最近 1 次 · SOP 检测发现效率问题",
      "上次优化失败 · ",
      "样本 ",
      "当前仅支持未绑定代码仓库的历史回放，Git / MR 流程暂不支持",
    ];
    for (const file of listGoDisplayFiles(repo)) {
      const rel = relative(repo, file).replace(/\\/g, "/");
      let src;
      try {
        src = readFileSync(file, "utf8");
      } catch {
        continue;
      }
      for (const g of extractGoDisplayStrings(src)) {
        const t = g.raw.trim();
        const hit = goNeedles.some(
          (n) =>
            t === n ||
            (n.endsWith("：") && t.startsWith(n)) ||
            (n.endsWith(" ") && t.startsWith(n.trimEnd())) ||
            (n.endsWith("失败") && t.startsWith(n)) ||
            (n.endsWith("成功") && t.startsWith(n)) ||
            (n.endsWith(" · ") && t.startsWith(n.trimEnd())),
        );
        if (!hit) continue;
        // Normalize dynamic suffixes to printf / known exact keys for dict check.
        let probe = t;
        if (/^执行器退出\s+\d+$/.test(t)) probe = "执行器退出 0";
        else if (t.startsWith("执行器失败：")) probe = "执行器失败：%s";
        else if (t.startsWith("收到 Agent 节点终态：")) probe = "收到 Agent 节点终态：%s";
        else if (t.startsWith("正在执行子 LOOP")) probe = "正在执行子 LOOP %s";
        else if (t.startsWith("Python 脚本执行成功")) {
          probe = "Python 脚本执行成功 · %s ms · 输出 %s bytes";
        } else if (t.startsWith("Python 脚本执行失败")) {
          probe = "Python 脚本执行失败 %s";
        } else if (t.startsWith("未调用 submit_gate_result")) {
          probe = "未调用 submit_gate_result";
        } else if (t === "最近 1 次 · " || t === "最近 1 次 ·") {
          probe = "最近 1 次 · %s";
        } else if (t.startsWith("最近 1 次 · ")) {
          // Keep exact known branches; dynamic signal joins → printf.
          if (
            ![
              "最近 1 次 · 一次成功，未发现异常",
              "最近 1 次 · 返工后成功",
              "最近 1 次 · 运行失败",
              "最近 1 次 · 进行中",
              "最近 1 次 · SOP 检测发现效率问题",
            ].includes(t)
          ) {
            probe = "最近 1 次 · %s";
          }
        } else if (t.startsWith("上次优化失败 ·")) {
          probe = "上次优化失败 · %s";
        } else if (/^样本 .+ 不可回放：/.test(t) || t === "样本 ") {
          probe = "样本 %s 不可回放：%s";
        }
        pushMissing(rel, src, { text: probe, index: g.index, kind: g.kind });
      }
    }
  }

  // Explicit fixtures the task requires.
  for (const fix of [...ENGINE_LOG_FIXTURES, ...EVOLUTION_GO_FIXTURES]) {
    if (isFullyTranslated(fix, translate)) continue;
    if (seen.has(fix)) continue;
    seen.add(fix);
    missing.push({
      file: "scripts/i18n-vi-coverage.mjs",
      line: 0,
      text: fix,
      kind: "fixture",
    });
  }

  return { missing, translate, dict };
}

export function formatMissing(missing) {
  return missing
    .map((m) => `${m.file}:${m.line}: ${JSON.stringify(m.text)}`)
    .join("\n");
}

/**
 * Shipped standalone HTML pages that render UI and must load boot.js + i18n.js
 * the same way bot-bind.html does. Dictionary keys alone are not enough — without
 * the runtime scripts the page stays Chinese even when keys exist.
 */
export const STANDALONE_I18N_PAGES = [
  "bot-approve.html",
  "bot-bind.html",
  "gongfeng-oauth-done.html",
  "vscode.html",
  "login.html",
  "index.html",
];

/**
 * Return pages that are missing /boot.js or /i18n.js script tags.
 * @returns {{file: string, missing: string[]}[]}
 */
export function findUnwiredStandalonePages(repo = REPO) {
  const bad = [];
  for (const name of STANDALONE_I18N_PAGES) {
    const rel = `web/${name}`;
    let src;
    try {
      src = readFileSync(join(repo, rel), "utf8");
    } catch {
      bad.push({ file: rel, missing: ["file missing"] });
      continue;
    }
    const missing = [];
    if (!/src=["']\/boot\.js(?:\?[^"']*)?["']/.test(src)) missing.push("boot.js");
    if (!/src=["']\/i18n\.js(?:\?[^"']*)?["']/.test(src)) missing.push("i18n.js");
    if (missing.length) bad.push({ file: rel, missing });
  }
  return bad;
}

/**
 * Chatbot preview shells: if they mention boot/i18n they must load them, unless
 * they intentionally stay CSP-sandbox (locale-aware title, no Han).
 * @returns {{file: string, missing: string[], reason?: string}[]}
 */
export function findUnwiredChatbotPreviewPages(repo = REPO) {
  const bad = [];
  for (const rel of CHATBOT_PREVIEW_PAGES) {
    const path = join(repo, rel);
    if (!existsSync(path)) continue;
    let src;
    try {
      src = readFileSync(path, "utf8");
    } catch {
      continue;
    }
    const loadsBoot = /src=["'][^"']*boot\.js(?:\?[^"']*)?["']/.test(src);
    const loadsI18n = /src=["'][^"']*i18n\.js(?:\?[^"']*)?["']/.test(src);
    const mentionsBootOrI18n = /\b(?:boot|i18n)\.js\b/.test(src);
    const titleM = src.match(/<title[^>]*>([^<]*)<\/title>/i);
    const title = titleM ? titleM[1] : "";
    const localeAware =
      /navigator\.language/i.test(src) && /document\.title\s*=/.test(src);
    // Strip comments before Han check so explanatory Chinese in comments is OK.
    const withoutComments = src
      .replace(/\/\*[\s\S]*?\*\//g, "")
      .replace(/(^|[^:])\/\/.*$/gm, "$1");
    const intentionalCsp =
      !loadsBoot &&
      !loadsI18n &&
      localeAware &&
      !HAN.test(title) &&
      !HAN.test(withoutComments);
    if (intentionalCsp) continue;
    if (loadsBoot && loadsI18n) continue;
    if (!mentionsBootOrI18n && !HAN.test(withoutComments)) continue;
    const missing = [];
    if (!loadsBoot) missing.push("boot.js");
    if (!loadsI18n) missing.push("i18n.js");
    if (missing.length) {
      bad.push({
        file: rel,
        missing,
        reason: mentionsBootOrI18n
          ? "mentions boot/i18n without loading scripts"
          : "contains Han without i18n wiring",
      });
    }
  }
  return bad;
}

/* ------------------------------------------------------------------ checks */

export const CHECK_NAMES = Object.freeze([
  "wiring",
  "shadow",
  "css",
  "go",
  "ast",
  "strings",
  "units",
]);

/** Checks that load lfTranslate and must run once per language. */
const LANG_SCOPED_CHECKS = new Set(["shadow", "ast", "strings", "units"]);

/** Parse `--only=a,b` / `--skip=a,b`. Default = all checks. */
export function parseCheckSelection(argv = process.argv.slice(2)) {
  let only = null;
  let skip = new Set();
  for (const arg of argv) {
    if (arg.startsWith("--only=")) {
      only = new Set(
        arg
          .slice("--only=".length)
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
      );
    } else if (arg.startsWith("--skip=")) {
      skip = new Set(
        arg
          .slice("--skip=".length)
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
      );
    }
  }
  const selected = [];
  for (const name of CHECK_NAMES) {
    if (only && !only.has(name)) continue;
    if (skip.has(name)) continue;
    selected.push(name);
  }
  return selected;
}

/** Parse `--lang=vi|en|both` (default both). */
export function parseLangSelection(argv = process.argv.slice(2)) {
  for (const arg of argv) {
    if (!arg.startsWith("--lang=")) continue;
    const v = arg.slice("--lang=".length).trim().toLowerCase();
    if (v === "vi" || v === "en") return [v];
    if (v === "both" || v === "all") return ["vi", "en"];
  }
  return ["vi", "en"];
}

/**
 * Assert web/i18n.js patches attachShadow + exposes lfI18nObserve, inventory
 * attachShadow call sites, and jsdom-probe open/closed shadow translation.
 */
export function assertI18nShadowHook(repo = REPO) {
  const rel = "web/i18n.js";
  const src = readFileSync(join(repo, rel), "utf8");
  const problems = [];
  if (!/Element\.prototype\.attachShadow\s*=/.test(src)) {
    problems.push(`${rel}: missing Element.prototype.attachShadow patch`);
  }
  if (!/lfI18nObserve/.test(src) || !/window\.lfI18nObserve\s*=/.test(src)) {
    problems.push(`${rel}: missing window.lfI18nObserve export`);
  }
  return problems;
}

/**
 * List attachShadow( call sites under web/ + chatbot/src (skip tests/vendor).
 * Closed roots must call lfI18nObserve nearby.
 */
export function inventoryAttachShadow(repo = REPO) {
  const files = [];
  for (const root of ["web", "chatbot/src"]) {
    walk(
      join(repo, root),
      (p) =>
        /\.(?:js|jsx|mjs|ts|tsx)$/.test(p) &&
        !/_test\.js$/i.test(p) &&
        !/\.(?:test|spec)\.[jt]sx?$/i.test(p),
      files,
    );
  }
  const sites = [];
  const callRe = /\.attachShadow\s*\(/g;
  for (const file of files) {
    const rel = relative(repo, file).replace(/\\/g, "/");
    let src;
    try {
      src = readFileSync(file, "utf8");
    } catch {
      continue;
    }
    let m;
    while ((m = callRe.exec(src)) !== null) {
      const window = src.slice(m.index, m.index + 220);
      const closed = /mode\s*:\s*['"]closed['"]/.test(window);
      const nearby = src.slice(
        Math.max(0, m.index - 400),
        Math.min(src.length, m.index + 600),
      );
      const observes = /lfI18nObserve\s*\(/.test(nearby);
      sites.push({
        file: rel,
        line: lineOf(src, m.index),
        closed,
        observes,
      });
    }
  }
  return sites;
}

export function findClosedShadowWithoutObserve(repo = REPO) {
  return inventoryAttachShadow(repo).filter((s) => s.closed && !s.observes);
}

/**
 * jsdom probe: open shadow (text + placeholder + aria-label) translates under
 * VI; later nodes translate; lfI18nObserve covers a closed-root simulation.
 * @returns {Promise<string[]>} problem messages (empty = ok)
 */
export async function probeShadowDomI18n(options = {}) {
  const repo = options.repo || REPO;
  const lang = normalizeCoverageLang(options.lang);
  const meta = dictMetaForLang(lang);
  const problems = [];
  let window;
  let document;
  try {
    const require = createRequire(join(repo, "webtest", "package.json"));
    const { JSDOM } = require("jsdom");
    const dom = new JSDOM(
      `<!doctype html><html data-lang="${lang}" lang="${lang}"><body></body></html>`,
      { url: "http://127.0.0.1/", runScripts: "outside-only" },
    );
    window = dom.window;
    document = window.document;
    const ctx = dom.getInternalVMContext();
    for (const file of [meta.file, "i18n.js"]) {
      new Script(readFileSync(join(repo, "web", file), "utf8"), {
        filename: file,
      }).runInContext(ctx);
    }
    await new Promise((r) => window.setTimeout(r, 0));

    if (typeof window.lfI18nObserve !== "function") {
      problems.push("window.lfI18nObserve is not a function after loading i18n.js");
    }
    if (typeof window.lfTranslate !== "function") {
      problems.push("window.lfTranslate is not a function after loading i18n.js");
      return problems;
    }

    const probeText = "提示词";
    const expect = window.lfTranslate(probeText);
    if (expect === probeText || HAN.test(expect)) {
      problems.push(
        `dict missing ${lang.toUpperCase()} for probe ${JSON.stringify(probeText)} (got ${JSON.stringify(expect)})`,
      );
      return problems;
    }

    const host = document.createElement("div");
    document.body.appendChild(host);
    const shadow = host.attachShadow({ mode: "open" });
    const span = document.createElement("span");
    span.textContent = probeText;
    const input = document.createElement("input");
    input.setAttribute("placeholder", probeText);
    input.setAttribute("aria-label", probeText);
    shadow.append(span, input);
    await new Promise((r) => window.setTimeout(r, 0));
    // Open roots rely on the prototype patch + observer; re-observe if jsdom
    // deferred the mutation callback.
    if (HAN.test(span.textContent || "")) window.lfI18nObserve(shadow);
    await new Promise((r) => window.setTimeout(r, 0));

    if (span.textContent !== expect) {
      problems.push(
        `open shadow text: want ${JSON.stringify(expect)}, got ${JSON.stringify(span.textContent)}`,
      );
    }
    if (input.getAttribute("placeholder") !== expect) {
      problems.push(
        `open shadow placeholder: want ${JSON.stringify(expect)}, got ${JSON.stringify(input.getAttribute("placeholder"))}`,
      );
    }
    if (input.getAttribute("aria-label") !== expect) {
      problems.push(
        `open shadow aria-label: want ${JSON.stringify(expect)}, got ${JSON.stringify(input.getAttribute("aria-label"))}`,
      );
    }

    const later = document.createElement("span");
    later.textContent = probeText;
    shadow.appendChild(later);
    await new Promise((r) => window.setTimeout(r, 0));
    if (HAN.test(later.textContent || "")) window.lfI18nObserve(shadow);
    await new Promise((r) => window.setTimeout(r, 0));
    if (later.textContent !== expect) {
      problems.push(
        `open shadow later node: want ${JSON.stringify(expect)}, got ${JSON.stringify(later.textContent)}`,
      );
    }

    // Closed-root simulation: DocumentFragment walked via lfI18nObserve.
    const frag = document.createDocumentFragment();
    const closedSpan = document.createElement("span");
    closedSpan.textContent = probeText;
    frag.appendChild(closedSpan);
    window.lfI18nObserve(frag);
    if (closedSpan.textContent !== expect) {
      problems.push(
        `lfI18nObserve(fragment): want ${JSON.stringify(expect)}, got ${JSON.stringify(closedSpan.textContent)}`,
      );
    }

    // Prefer a real closed shadow when the runtime supports it.
    try {
      const closedHost = document.createElement("div");
      document.body.appendChild(closedHost);
      const closedRoot = closedHost.attachShadow({ mode: "closed" });
      const c = document.createElement("span");
      c.textContent = probeText;
      closedRoot.appendChild(c);
      window.lfI18nObserve(closedRoot);
      if (c.textContent !== expect) {
        problems.push(
          `closed shadow via lfI18nObserve: want ${JSON.stringify(expect)}, got ${JSON.stringify(c.textContent)}`,
        );
      }
    } catch {
      // jsdom without closed shadows — fragment probe above is enough.
    }
  } catch (err) {
    problems.push(`shadow probe failed: ${err?.message || err}`);
  } finally {
    try {
      window?.close?.();
    } catch {
      /* ignore */
    }
  }
  return problems;
}

export async function runShadowCheck(repo = REPO, lang = "vi") {
  const problems = [
    ...assertI18nShadowHook(repo),
    ...findClosedShadowWithoutObserve(repo).map(
      (s) =>
        `${s.file}:${s.line}: closed attachShadow without nearby lfI18nObserve`,
    ),
  ];
  problems.push(...(await probeShadowDomI18n({ repo, lang })));
  return problems;
}

/** Decode CSS unicode escapes (\4E2D / \4e2d ) into characters. */
export function decodeCssEscapes(value) {
  return String(value || "").replace(
    /\\([0-9a-fA-F]{1,6})\s?/g,
    (_, hex) => {
      try {
        return String.fromCodePoint(parseInt(hex, 16));
      } catch {
        return "";
      }
    },
  );
}

/**
 * Find `content:` declarations whose value contains Han (raw or CSS-escaped).
 * Comments do not count. Empty / attr() / var() without Han are OK.
 */
export function findCssHanContent(src, { file = "" } = {}) {
  const findings = [];
  // Strip comments first so Han inside /* … */ is ignored.
  const cleaned = String(src || "")
    .replace(/\/\*[\s\S]*?\*\//g, (m) => m.replace(/[^\n]/g, " "));
  const re = /content\s*:\s*([^;{}]+)/gi;
  let m;
  while ((m = re.exec(cleaned)) !== null) {
    const rawVal = m[1].trim();
    // Skip non-string utilities that cannot carry chrome copy.
    if (/^(?:none|normal|open-quote|close-quote|inherit|initial|unset)\b/i.test(rawVal)) {
      continue;
    }
    const decoded = decodeCssEscapes(rawVal);
    if (!HAN.test(decoded) && !HAN.test(rawVal)) continue;
    // attr(...) / var(...) without Han in the declaration itself are OK even
    // when the function name sits next to other tokens.
    const stringBodies = [
      ...rawVal.matchAll(/(["'])((?:\\.|(?!\1).)*)\1/g),
    ].map((x) => decodeCssEscapes(x[2]));
    const hasHanString = stringBodies.some((b) => HAN.test(b));
    const hasHanEscape = /\\[0-9a-fA-F]{1,6}/.test(rawVal) && HAN.test(decoded);
    // Bare Han outside quotes (rare) still counts.
    const bare = decodeCssEscapes(rawVal.replace(/(["'])((?:\\.|(?!\1).)*)\1/g, " "));
    if (!hasHanString && !hasHanEscape && !HAN.test(bare)) continue;
    findings.push({
      file,
      line: lineOf(cleaned, m.index),
      value: rawVal.slice(0, 120),
    });
  }
  return findings;
}

export function listCssFiles(repo = REPO) {
  const files = [];
  walk(join(repo, "web"), (p) => p.endsWith(".css"), files);
  walk(join(repo, "chatbot"), (p) => p.endsWith(".css"), files);
  return files.sort();
}

/** Scan CSS files + <style> blocks in HTML for Han `content:`. */
export function findCssHanViolations(repo = REPO) {
  const out = [];
  for (const file of listCssFiles(repo)) {
    const rel = relative(repo, file).replace(/\\/g, "/");
    let src;
    try {
      src = readFileSync(file, "utf8");
    } catch {
      continue;
    }
    out.push(...findCssHanContent(src, { file: rel }));
  }
  // <style> blocks in shipped HTML.
  const htmlFiles = [];
  walk(join(repo, "web"), (p) => p.endsWith(".html"), htmlFiles);
  for (const rel of [
    "chatbot/index.html",
    ...CHATBOT_PREVIEW_PAGES,
  ]) {
    const p = join(repo, rel);
    if (existsSync(p)) htmlFiles.push(p);
  }
  for (const file of htmlFiles) {
    const rel = relative(repo, file).replace(/\\/g, "/");
    let html;
    try {
      html = readFileSync(file, "utf8");
    } catch {
      continue;
    }
    const styleRe = /<style\b[^>]*>([\s\S]*?)<\/style>/gi;
    let sm;
    while ((sm = styleRe.exec(html)) !== null) {
      const block = sm[1];
      const hits = findCssHanContent(block, { file: rel });
      const baseLine = lineOf(html, sm.index);
      for (const h of hits) {
        out.push({ ...h, line: baseLine + h.line - 1 });
      }
    }
  }
  return out;
}

/**
 * Intentional Chinese INPUT matchers / keyword switches in Go.
 * Each entry needs a reason. Prefer file+text/re so new literals still fail.
 */
export const GO_HAN_ALLOWLIST = [
  {
    file: "internal/httpapi/bot_clarify.go",
    reason: "Chinese clarify bot command / phrase INPUT matchers",
  },
  {
    file: "internal/httpapi/bot_node_answer.go",
    reason: "Chinese Answer:/问题： INPUT prefixes for node replies",
  },
  {
    file: "internal/botinteraction/cards.go",
    reason: "Card meta-line / status INPUT matchers (需求：/回答方式：/过期…)",
  },
  {
    file: "internal/botinteraction/push_card.go",
    reason: "Legacy Chinese card suffix / confirmation INPUT matchers",
  },
  {
    file: "internal/botinteraction/service.go",
    reason: "Chinese new-session command INPUT aliases",
  },
  {
    file: "internal/httpapi/assistant_proposals.go",
    reason: "LOOP/SOP intent + refusal INPUT regexes",
  },
  {
    file: "internal/httpapi/assistant_presentation.go",
    reason: "Chinese page-number INPUT parsers (第N页)",
  },
  {
    file: "internal/httpapi/assistant.go",
    reason: "Chinese assistant reply/refusal classifier INPUT matchers",
  },
  {
    file: "internal/httpapi/assistant_workbench.go",
    reason: "Chinese workbench path/upload cue INPUT matchers",
  },
  {
    file: "internal/httpapi/bot_identities.go",
    reason: "Chinese bind/unbind command INPUT matchers",
  },
  {
    file: "internal/httpapi/bot_interactions.go",
    reason: "Chinese unbind command INPUT matcher",
  },
  {
    file: "internal/httpapi/clarify_mcp.go",
    reason: "工蜂 site-name INPUT matcher",
  },
  {
    file: "internal/tracker/service.go",
    reason: "TAPD/Chinese status + priority keyword INPUT switches",
  },
  {
    file: "internal/domain/sop_lane.go",
    reason: "Chinese lane/delivery keyword switches",
  },
  {
    file: "internal/domain/mr.go",
    reason: "Chinese MR title keyword switches",
  },
  {
    file: "internal/domain/user.go",
    reason: "国际站/国内站 site keyword switches",
  },
  {
    file: "internal/domain/issue.go",
    reason: "Chinese issue-status keyword switch (已关闭)",
  },
  {
    file: "internal/domain/run.go",
    reason: "Legacy waiting-status INPUT matcher (等待人工确认)",
  },
  {
    file: "internal/domain/bot_node_question.go",
    reason: "回答方式： card prefix INPUT matcher",
  },
  {
    file: "internal/repo/delivery.go",
    reason: "Chinese delivery-phase keyword switches",
  },
  {
    file: "internal/schedule/service.go",
    reason: "Chinese schedule/clarify status keyword matchers",
  },
  {
    file: "internal/engine/run_events.go",
    reason: "Legacy Chinese activity-label INPUT matchers (工具完成…)",
  },
  {
    file: "internal/gitwork/repository_cache.go",
    reason: "Chinese git progress verb INPUT matchers (克隆/更新)",
  },
  {
    file: "internal/repo/assistant_context.go",
    text: "已确认并执行 ",
    reason: "Legacy draft-confirm cue matcher",
  },
  {
    file: "internal/repo/assistant_context.go",
    text: "请核对这条草稿的保存回执，继续完成原始请求",
    reason: "Legacy draft-receipt cue matcher",
  },
  {
    file: "internal/repo/assistant_session_cleanup.go",
    text: "定时 · ",
    reason: "Schedule-title prefix matcher for cleanup",
  },
];

/** AST shapes that are known noise (keep minimal). */
export const ALLOWLIST_AST = [
  // Empty by default — add { segment, reason } only for proven non-UI noise.
];

function goAllowlisted(rel, text) {
  const t = String(text || "");
  for (const entry of GO_HAN_ALLOWLIST) {
    const fileOk =
      typeof entry.file === "string"
        ? rel === entry.file || rel.endsWith("/" + entry.file)
        : entry.file instanceof RegExp
          ? entry.file.test(rel)
          : false;
    if (!fileOk) continue;
    if (entry.text != null) {
      if (t === entry.text || t.includes(entry.text)) return entry;
      continue;
    }
    if (entry.re instanceof RegExp) {
      if (entry.re.test(t)) return entry;
      continue;
    }
    // File-level allow (intentional matcher-only files).
    return entry;
  }
  return null;
}

function astAllowlisted(segment) {
  const s = String(segment || "");
  for (const entry of ALLOWLIST_AST) {
    if (entry.segment != null && entry.segment === s) return entry;
    if (entry.re instanceof RegExp && entry.re.test(s)) return entry;
  }
  return null;
}

/**
 * Extract Go string / raw / rune literals that contain Han.
 * Skips line and block comments.
 */
export function extractGoHanLiterals(src) {
  const found = [];
  let i = 0;
  const n = src.length;
  while (i < n) {
    const c = src[i];
    if (c === "/" && src[i + 1] === "/") {
      i += 2;
      while (i < n && src[i] !== "\n") i++;
      continue;
    }
    if (c === "/" && src[i + 1] === "*") {
      i += 2;
      while (i + 1 < n && !(src[i] === "*" && src[i + 1] === "/")) i++;
      i += 2;
      continue;
    }
    if (c === '"') {
      const start = i;
      i++;
      let raw = "";
      while (i < n) {
        if (src[i] === "\\") {
          raw += src[i] + (src[i + 1] || "");
          i += 2;
          continue;
        }
        if (src[i] === '"') {
          i++;
          break;
        }
        raw += src[i++];
      }
      const text = raw
        .replace(/\\u([0-9a-fA-F]{4})/g, (_, h) =>
          String.fromCharCode(parseInt(h, 16)),
        )
        .replace(/\\U([0-9a-fA-F]{8})/g, (_, h) => {
          try {
            return String.fromCodePoint(parseInt(h, 16));
          } catch {
            return "";
          }
        })
        .replace(/\\x([0-9a-fA-F]{2})/g, (_, h) =>
          String.fromCharCode(parseInt(h, 16)),
        )
        .replace(/\\n/g, "\n")
        .replace(/\\t/g, "\t")
        .replace(/\\r/g, "\r")
        .replace(/\\"/g, '"')
        .replace(/\\\\/g, "\\");
      if (HAN.test(text)) {
        found.push({ text, index: start, kind: "string" });
      }
      continue;
    }
    if (c === "`") {
      const start = i;
      i++;
      let raw = "";
      while (i < n && src[i] !== "`") raw += src[i++];
      if (src[i] === "`") i++;
      if (HAN.test(raw)) found.push({ text: raw, index: start, kind: "raw" });
      continue;
    }
    if (c === "'") {
      const start = i;
      i++;
      let raw = "";
      while (i < n) {
        if (src[i] === "\\") {
          raw += src[i] + (src[i + 1] || "");
          i += 2;
          continue;
        }
        if (src[i] === "'") {
          i++;
          break;
        }
        raw += src[i++];
      }
      const text = raw
        .replace(/\\u([0-9a-fA-F]{4})/g, (_, h) =>
          String.fromCharCode(parseInt(h, 16)),
        )
        .replace(/\\n/g, "\n")
        .replace(/\\t/g, "\t")
        .replace(/\\'/g, "'")
        .replace(/\\\\/g, "\\");
      if (HAN.test(text)) {
        found.push({ text, index: start, kind: "rune" });
      }
      continue;
    }
    i++;
  }
  return found;
}

export function listGoSourceFiles(repo = REPO) {
  const out = [];
  walk(
    join(repo, "internal"),
    (p) => p.endsWith(".go") && !p.endsWith("_test.go"),
    out,
  );
  return out.sort();
}

/**
 * Han string/rune/raw literals in internal/**\/*.go not on GO_HAN_ALLOWLIST.
 * @returns {{file:string,line:number,text:string,kind:string}[]}
 */
export function findGoHanViolations(repo = REPO) {
  const violations = [];
  for (const file of listGoSourceFiles(repo)) {
    const rel = relative(repo, file).replace(/\\/g, "/");
    let src;
    try {
      src = readFileSync(file, "utf8");
    } catch {
      continue;
    }
    for (const lit of extractGoHanLiterals(src)) {
      if (goAllowlisted(rel, lit.text)) continue;
      violations.push({
        file: rel,
        line: lineOf(src, lit.index),
        text: lit.text,
        kind: lit.kind,
      });
    }
  }
  return violations;
}

export function formatGoHanViolations(list) {
  return list
    .map((v) => `${v.file}:${v.line}: ${JSON.stringify(v.text)} [${v.kind}]`)
    .join("\n");
}

export function runCoverage() {
  const { missing } = findMissing();
  return missing;
}

export function formatCssHanViolations(list) {
  return list
    .map((v) => `${v.file}:${v.line}: content: ${v.value}`)
    .join("\n");
}

/**
 * Run selected leftover-Chinese checks. Returns { ok, results }.
 * Each result: { name, ok, summary, details? }.
 * Lang-scoped checks (shadow/ast/strings/units) run once per options.langs.
 */
export async function runLeftoverChecks(options = {}) {
  const repo = options.repo || REPO;
  const argv = options.argv || [];
  const selected = options.checks || parseCheckSelection(argv);
  const langs = options.langs || parseLangSelection(argv);
  const results = [];

  const push = (name, ok, summary, details) => {
    results.push({ name, ok, summary, details });
  };

  for (const name of selected) {
    if (name === "wiring") {
      const unwired = [
        ...findUnwiredStandalonePages(repo),
        ...findUnwiredChatbotPreviewPages(repo),
      ];
      if (unwired.length) {
        push(
          "wiring",
          false,
          `${unwired.length} page(s) missing boot.js / i18n.js wiring`,
          unwired
            .map(
              (u) =>
                `${u.file}: missing ${u.missing.join(", ")}${u.reason ? ` (${u.reason})` : ""}`,
            )
            .join("\n"),
        );
      } else {
        push("wiring", true, "wiring: ok");
      }
      continue;
    }

    if (name === "css") {
      const hits = findCssHanViolations(repo);
      if (hits.length) {
        push(
          "css",
          false,
          `css: ${hits.length} Han content:`,
          formatCssHanViolations(hits),
        );
      } else {
        push("css", true, "css: 0 Han content:");
      }
      continue;
    }

    if (name === "go") {
      const hits = findGoHanViolations(repo);
      if (hits.length) {
        push(
          "go",
          false,
          `go: ${hits.length} Han literal(s) outside GO_HAN_ALLOWLIST`,
          formatGoHanViolations(hits),
        );
      } else {
        push("go", true, "go: 0 Han outside allowlist");
      }
      continue;
    }

    if (!LANG_SCOPED_CHECKS.has(name)) {
      push(name, false, `unknown check: ${name}`);
      continue;
    }

    for (const lang of langs) {
      const tag = langs.length > 1 ? `[${lang}] ` : "";

      if (name === "shadow") {
        const problems = await runShadowCheck(repo, lang);
        if (problems.length) {
          push(
            "shadow",
            false,
            `${tag}shadow: ${problems.length} problem(s)`,
            problems.join("\n"),
          );
        } else {
          push("shadow", true, `${tag}shadow: ok`);
        }
        continue;
      }

      if (name === "ast") {
        let translate;
        try {
          translate = createRuntimeTranslator({ repo, lang }).translate;
        } catch (err) {
          push(
            "ast",
            false,
            `${tag}ast: translator failed (${err?.message || err})`,
          );
          continue;
        }
        const leftovers = findLeftoverAst({ repo, translate }).filter(
          (x) => !astAllowlisted(x.segment),
        );
        if (leftovers.length) {
          push(
            "ast",
            false,
            `${tag}ast: ${leftovers.length} leftover segment(s)`,
            formatAstLeftovers(leftovers),
          );
        } else {
          push("ast", true, `${tag}ast: 0 leftovers`);
        }
        continue;
      }

      if (name === "strings") {
        const missing = findMissing({ repo, lang }).missing;
        if (missing.length) {
          push(
            "strings",
            false,
            `${tag}${missing.length} uncovered Chinese UI strings`,
            formatMissing(missing),
          );
        } else {
          push("strings", true, `${tag}0 uncovered Chinese UI strings`);
        }
        continue;
      }

      if (name === "units") {
        let leftovers;
        try {
          leftovers = findUnitFragmentLeftovers({ repo, lang });
        } catch (err) {
          push(
            "units",
            false,
            `${tag}units: translator failed (${err?.message || err})`,
          );
          continue;
        }
        if (leftovers.length) {
          push(
            "units",
            false,
            `${tag}units: ${leftovers.length} untranslated probe(s)`,
            leftovers
              .map((l) => `${JSON.stringify(l.text)} => ${JSON.stringify(l.out)}`)
              .join("\n"),
          );
        } else {
          push("units", true, `${tag}units: 0 leftover probes`);
        }
      }
    }
  }

  return { ok: results.every((r) => r.ok), results };
}

async function main() {
  const argv = process.argv.slice(2);
  const selected = parseCheckSelection(argv);
  if (!selected.length) {
    console.error("no checks selected (check --only / --skip names)");
    process.exit(2);
  }
  const langs = parseLangSelection(argv);
  const { ok, results } = await runLeftoverChecks({
    checks: selected,
    langs,
    argv,
  });
  for (const r of results) {
    if (r.ok) console.log(r.summary);
    else {
      console.error(r.summary);
      if (r.details) console.error(r.details);
    }
  }
  process.exit(ok ? 0 : 1);
}

const isMain =
  process.argv[1] &&
  resolve(process.argv[1]) === fileURLToPath(import.meta.url);

if (isMain) {
  main().catch((err) => {
    console.error(err);
    process.exit(2);
  });
}
