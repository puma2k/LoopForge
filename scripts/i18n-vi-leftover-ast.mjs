/**
 * Token/AST-ish leftover-Chinese pass over the JS that the UI ships.
 *
 * Why: scripts/i18n-vi-coverage.mjs extracts display strings with regexes and
 * checks each literal on its own. Runtime strings are often built by
 * concatenation or templates ('已选 ' + n + ' 项', `共 ${n} 条，${a}`), so the
 * DOM text node is the JOINED string. This pass tokenizes JavaScript for real
 * (string literals with escapes, template literals with nested `${…}`, regex
 * literals, comments), rebuilds `+` chains and templates, replaces every
 * non-literal operand ("hole") with BOTH a digit ("7") and a Latin word
 * ("Foo"), splits HTML-in-JS into DOM text/attr segments, and pushes every
 * segment through the real web/i18n.js translator. Any segment that still
 * contains Han fails.
 *
 * Tolerances (so a regression is reported instead of a crash):
 *   - unterminated quotes (JSX text such as `<p>Don't</p>`) end at the newline;
 *   - unbalanced `${}` / groups are closed at EOF;
 *   - ternary / `||` / `??` holes made of string literals are expanded to each
 *     literal branch (`${on?'已启用':'已停用'} 3 个` yields both branches).
 *
 * Skipped on purpose (matchers, never rendered): operands of ===/!==/==/!=,
 * `case 'x':`, first arg of .includes/.indexOf/.startsWith/.endsWith/.test/
 * .match/.split/.search/new RegExp/console.*, and `[...].includes(x)` arrays.
 *
 * Imported by scripts/i18n-vi-coverage.mjs, which is the single entry
 * (`node scripts/i18n-vi-coverage.mjs`; AST pass alone: `--only=ast`).
 */
import { readFileSync, readdirSync, statSync, existsSync } from "node:fs";
import { join, relative, resolve } from "node:path";

const HAN = /[\u3400-\u9fff]/;

/** Digit and Latin substitutes for non-literal operands. */
export const HOLE_FILLS = Object.freeze({ digit: "7", latin: "Foo" });
/** Markup/icon holes render as an element, i.e. a DOM boundary (no text). */
const MARKUP_FILL = "<i></i>";

const ATTR_NAMES = new Set([
  "title",
  "placeholder",
  "alt",
  "aria-label",
  "aria-placeholder",
  "aria-description",
  "aria-roledescription",
  "data-tip",
  "data-tooltip",
  "data-title",
]);

const MATCHER_METHODS = new Set([
  "includes",
  "indexOf",
  "lastIndexOf",
  "startsWith",
  "endsWith",
  "test",
  "match",
  "matchAll",
  "split",
  "search",
]);
const CONSOLE_METHODS = new Set(["log", "warn", "error", "debug", "info", "trace"]);
const LFT_NAMES = new Set(["lfT"]);
const CMP_OPS = new Set(["===", "!==", "==", "!="]);
const SKIP_DIRS = new Set(["node_modules", "monaco", "vscode-web", "vendor", ".git"]);

/* ------------------------------------------------------------------ lexer */

function cookEscapes(raw) {
  return raw.replace(
    /\\(?:u\{([0-9a-fA-F]+)\}|u([0-9a-fA-F]{4})|x([0-9a-fA-F]{2})|\r?\n|([\s\S]))/g,
    (_, cp, u4, x2, ch) => {
      if (cp) return String.fromCodePoint(parseInt(cp, 16));
      if (u4) return String.fromCharCode(parseInt(u4, 16));
      if (x2) return String.fromCharCode(parseInt(x2, 16));
      if (ch === undefined) return ""; // line continuation
      const map = { n: "\n", r: "\r", t: "\t", b: "\b", f: "\f", v: "\v", 0: "\0" };
      return map[ch] ?? ch;
    },
  );
}

const REGEX_PREV_KEYWORDS = new Set([
  "return",
  "typeof",
  "case",
  "in",
  "of",
  "delete",
  "void",
  "throw",
  "new",
  "else",
  "do",
  "yield",
  "await",
]);

const MULTI_PUNCT = [
  "...",
  "===",
  "!==",
  "**=",
  "<<=",
  ">>=",
  "&&=",
  "||=",
  "??=",
  "=>",
  "==",
  "!=",
  "<=",
  ">=",
  "&&",
  "||",
  "??",
  "?.",
  "++",
  "--",
  "+=",
  "-=",
  "*=",
  "/=",
  "%=",
  "&=",
  "|=",
  "^=",
  "<<",
  ">>",
  "**",
];

/**
 * Tokenize JavaScript. Token shapes:
 *   {t:"str", v, line}                       cooked string literal
 *   {t:"tpl", quasis:string[], exprs:Token[][], line}
 *   {t:"id"|"num"|"re"|"punct", v, line}
 * Comments are dropped. Never throws.
 */
export function tokenizeJs(src) {
  const s = String(src ?? "");
  let i = 0;
  let line = 1;
  const n = s.length;

  function lexUntil(stopAtCloseBrace) {
    const out = [];
    let depth = 0;
    const prevAllowsRegex = () => {
      const p = out[out.length - 1];
      if (!p) return true;
      if (p.t === "num" || p.t === "str" || p.t === "tpl" || p.t === "re") return false;
      if (p.t === "id") return REGEX_PREV_KEYWORDS.has(p.v);
      if (p.t === "punct") return !(p.v === ")" || p.v === "]" || p.v === "++" || p.v === "--");
      return true;
    };
    while (i < n) {
      const c = s[i];
      if (c === "\n") {
        line++;
        i++;
        continue;
      }
      if (c === " " || c === "\t" || c === "\r" || c === "\u00a0" || c === "\ufeff") {
        i++;
        continue;
      }
      if (c === "/" && s[i + 1] === "/") {
        while (i < n && s[i] !== "\n") i++;
        continue;
      }
      if (c === "/" && s[i + 1] === "*") {
        i += 2;
        while (i < n && !(s[i] === "*" && s[i + 1] === "/")) {
          if (s[i] === "\n") line++;
          i++;
        }
        i += 2;
        continue;
      }
      if (c === "'" || c === '"') {
        const q = c;
        const startLine = line;
        let j = i + 1;
        let raw = "";
        let closed = false;
        while (j < n) {
          const ch = s[j];
          if (ch === "\\") {
            raw += ch + (s[j + 1] ?? "");
            if (s[j + 1] === "\n") line++;
            j += 2;
            continue;
          }
          if (ch === "\n") break; // tolerate unterminated (JSX text)
          if (ch === q) {
            closed = true;
            j++;
            break;
          }
          raw += ch;
          j++;
        }
        i = j;
        if (closed) out.push({ t: "str", v: cookEscapes(raw), line: startLine });
        else out.push({ t: "punct", v: "?unterminated", line: startLine });
        continue;
      }
      if (c === "`") {
        const startLine = line;
        i++;
        const quasis = [];
        const exprs = [];
        let raw = "";
        while (i < n) {
          const ch = s[i];
          if (ch === "\\") {
            raw += ch + (s[i + 1] ?? "");
            if (s[i + 1] === "\n") line++;
            i += 2;
            continue;
          }
          if (ch === "`") {
            i++;
            break;
          }
          if (ch === "$" && s[i + 1] === "{") {
            i += 2;
            quasis.push(cookEscapes(raw));
            raw = "";
            exprs.push(lexUntil(true));
            continue;
          }
          if (ch === "\n") line++;
          raw += ch;
          i++;
        }
        quasis.push(cookEscapes(raw));
        out.push({ t: "tpl", quasis, exprs, line: startLine });
        continue;
      }
      if (/[0-9]/.test(c) || (c === "." && /[0-9]/.test(s[i + 1] || ""))) {
        let j = i + 1;
        while (j < n && /[0-9a-zA-Z_.]/.test(s[j])) j++;
        out.push({ t: "num", v: s.slice(i, j), line });
        i = j;
        continue;
      }
      if (/[A-Za-z_$\u00c0-\uffff]/.test(c)) {
        let j = i + 1;
        while (j < n && /[A-Za-z0-9_$\u00c0-\uffff]/.test(s[j])) j++;
        out.push({ t: "id", v: s.slice(i, j), line });
        i = j;
        continue;
      }
      if (c === "/" && prevAllowsRegex()) {
        let j = i + 1;
        let inClass = false;
        let ok = false;
        while (j < n && s[j] !== "\n") {
          const ch = s[j];
          if (ch === "\\") {
            j += 2;
            continue;
          }
          if (ch === "[") inClass = true;
          else if (ch === "]") inClass = false;
          else if (ch === "/" && !inClass) {
            ok = true;
            j++;
            break;
          }
          j++;
        }
        if (ok) {
          while (j < n && /[a-z]/.test(s[j])) j++;
          out.push({ t: "re", v: s.slice(i, j), line });
          i = j;
          continue;
        }
      }
      if (stopAtCloseBrace) {
        if (c === "{") depth++;
        else if (c === "}") {
          if (depth === 0) {
            i++;
            return out;
          }
          depth--;
        }
      }
      let punct = c;
      for (const m of MULTI_PUNCT) {
        if (s.startsWith(m, i)) {
          punct = m;
          break;
        }
      }
      out.push({ t: "punct", v: punct, line });
      i += punct.length;
    }
    return out;
  }

  return lexUntil(false);
}

/* ------------------------------------------------------------ chain parse */

const isP = (t, v) => t && t.t === "punct" && t.v === v;
const isId = (t, v) => t && t.t === "id" && (v === undefined || t.v === v);

function matchClose(tokens, open, lo, hi) {
  const pair = { "(": ")", "[": "]", "{": "}" };
  const want = pair[tokens[open].v];
  const opener = tokens[open].v;
  let depth = 0;
  for (let k = open; k < hi; k++) {
    const t = tokens[k];
    if (t.t !== "punct") continue;
    if (t.v === opener) depth++;
    else if (t.v === want) {
      depth--;
      if (depth === 0) return k;
    }
  }
  return hi; // unbalanced: close at end
}

/**
 * Top-level string-literal branches inside a ternary / || / ?? / && group.
 * An empty literal is a real shape only for `?:` (`${skipped?'，跳过…':''}`);
 * as an `||''` fallback it is just "no value" and is not expanded.
 */
function branchLiterals(tokens, lo, hi) {
  let depth = 0;
  let hasTernary = false;
  let hasLogical = false;
  const lits = [];
  for (let k = lo; k < hi; k++) {
    const t = tokens[k];
    if (t.t === "punct") {
      if (t.v === "(" || t.v === "[" || t.v === "{") depth++;
      else if (t.v === ")" || t.v === "]" || t.v === "}") depth--;
      else if (depth === 0 && t.v === "?") hasTernary = true;
      else if (depth === 0 && (t.v === "||" || t.v === "??" || t.v === "&&")) hasLogical = true;
    } else if (depth === 0 && t.t === "str") lits.push(t.v);
    else if (depth === 0 && t.t === "tpl" && t.exprs.length === 0) lits.push(t.quasis[0]);
  }
  if (!hasTernary && !hasLogical) return [];
  return hasTernary ? lits : lits.filter((l) => l !== "");
}

const MARKUP_NAME = /(?:HTML|Html|Icon|Glyph|Spinner|Logo|Lamp)$|^(?:ic|icon)$/;

/**
 * A hole whose value is markup/icon (keyHTML, statusBadgeHTML(r), credentialGlyph(…)) becomes
 * element nodes, not text: the Han next to it is a separate DOM text node. `escapeHTML(x)`
 * is plain text and does not count.
 */
function isMarkupHole(tokens, lo, hi) {
  let depth = 0;
  let name = null;
  for (let k = lo; k < hi; k++) {
    const t = tokens[k];
    if (t.t === "punct") {
      if (t.v === "(" || t.v === "[" || t.v === "{") {
        if (depth === 0 && t.v === "(" && name) break;
        depth++;
      } else if (t.v === ")" || t.v === "]" || t.v === "}") depth--;
    } else if (depth === 0 && t.t === "id") name = t.v;
  }
  return !!name && !/^escape/i.test(name) && MARKUP_NAME.test(name);
}

function isOperandStart(t) {
  if (!t) return false;
  if (t.t === "str" || t.t === "tpl" || t.t === "num" || t.t === "id" || t.t === "re") return true;
  return t.t === "punct" && (t.v === "(" || t.v === "[");
}

/**
 * Walk tokens[lo,hi) and emit rebuilt string chains.
 * emit({pieces, line, matcher}) — pieces: {lit} | {hole, branches}
 */
function processRange(tokens, lo, hi, emit, ctx = {}) {
  let i = lo;
  while (i < hi) {
    const startTok = tokens[i];
    // skip unary / spread prefix tokens
    if (!isOperandStart(startTok)) {
      i++;
      continue;
    }
    const prev = tokens[i - 1];
    const chain = [];
    let k = i;
    let sawLit = false;
    let line = startTok.line;
    let lastEnd = i;
    for (;;) {
      const op = parseOperand(tokens, k, hi, emit, ctx);
      if (!op) break;
      chain.push(...op.pieces);
      if (op.lit) sawLit = true;
      lastEnd = op.end;
      if (isP(tokens[op.end], "+") && isOperandStart(tokens[op.end + 1])) {
        k = op.end + 1;
        continue;
      }
      break;
    }
    if (sawLit) {
      const next = tokens[lastEnd];
      emit({
        pieces: chain,
        line,
        matcher: ctx.matcher || isMatcherContext(tokens, i, lastEnd, prev, next, ctx.aliases),
      });
    }
    i = Math.max(lastEnd, i + 1);
  }
}

function isMatcherContext(tokens, start, end, prev, next, aliases = LFT_NAMES) {
  if (prev && prev.t === "punct" && CMP_OPS.has(prev.v)) return true;
  if (next && next.t === "punct" && CMP_OPS.has(next.v)) return true;
  if (isId(prev, "case")) return true;
  if (isP(prev, "(")) {
    const fn = tokens[start - 2];
    const dot = tokens[start - 3];
    if (fn && fn.t === "id") {
      // lfT(zh, en[, vi]) resolves to vi || dict[zh] || en || zh: with an English
      // fallback the zh argument can never reach the DOM in VI mode.
      if (aliases.has(fn.v) && isP(next, ",")) return true;
      if (isP(dot, ".") && MATCHER_METHODS.has(fn.v)) return true;
      if (fn.v === "RegExp" && isId(dot, "new")) return true;
      if (isP(dot, ".") && CONSOLE_METHODS.has(fn.v) && isId(tokens[start - 4], "console")) return true;
    }
  }
  return false;
}

function consumeTrailers(tokens, k, hi, emit, ctx) {
  let trailing = false;
  for (;;) {
    const t = tokens[k];
    if (isP(t, ".") || isP(t, "?.")) {
      if (tokens[k + 1] && (tokens[k + 1].t === "id" || tokens[k + 1].t === "num")) {
        k += 2;
        trailing = true;
        continue;
      }
      break;
    }
    if (isP(t, "(") || isP(t, "[")) {
      const close = matchClose(tokens, k, k, hi);
      processRange(tokens, k + 1, close, emit, ctx);
      k = Math.min(close + 1, hi);
      trailing = true;
      continue;
    }
    break;
  }
  return { k, trailing };
}

function parseOperand(tokens, k, hi, emit, ctx) {
  const t = tokens[k];
  if (!t) return null;
  if (t.t === "str") {
    const { k: end, trailing } = consumeTrailers(tokens, k + 1, hi, emit, ctx);
    if (trailing) {
      // transformed literal (e.g. 'x'.replace(...)): check the raw text alone and treat the
      // whole operand as a hole inside the surrounding chain.
      emit({ pieces: [{ lit: t.v }], line: t.line, matcher: ctx.matcher });
      return { end, pieces: [{ hole: true, branches: [] }], lit: false };
    }
    return { end, pieces: [{ lit: t.v }], lit: true };
  }
  if (t.t === "tpl") {
    const pieces = [];
    t.quasis.forEach((q, idx) => {
      if (q) pieces.push({ lit: q });
      if (idx < t.exprs.length) {
        const ex = t.exprs[idx];
        processRange(ex, 0, ex.length, emit, ctx);
        pieces.push({
          hole: true,
          markup: isMarkupHole(ex, 0, ex.length),
          branches: branchLiterals(ex, 0, ex.length),
        });
      }
    });
    const { k: end, trailing } = consumeTrailers(tokens, k + 1, hi, emit, ctx);
    if (trailing) {
      emit({ pieces, line: t.line, matcher: ctx.matcher });
      return { end, pieces: [{ hole: true, branches: [] }], lit: false };
    }
    return { end, pieces, lit: true };
  }
  if (t.t === "id" || t.t === "num" || t.t === "re") {
    const { k: end } = consumeTrailers(tokens, k + 1, hi, emit, ctx);
    return {
      end,
      pieces: [{ hole: true, markup: isMarkupHole(tokens, k, end), branches: [] }],
      lit: false,
    };
  }
  if (isP(t, "(") || isP(t, "[")) {
    const close = matchClose(tokens, k, k, hi);
    let inner = ctx;
    if (isP(t, "[")) {
      const after = tokens[close + 1];
      const method = tokens[close + 2];
      if (isP(after, ".") && method && MATCHER_METHODS.has(method.v)) {
        inner = { ...ctx, matcher: true };
      }
    }
    processRange(tokens, k + 1, close, emit, inner);
    const branches = isP(t, "(") ? branchLiterals(tokens, k + 1, close) : [];
    const { k: end } = consumeTrailers(tokens, Math.min(close + 1, hi), hi, emit, ctx);
    return { end, pieces: [{ hole: true, branches }], lit: false };
  }
  return null;
}

/* ------------------------------------------------------------ public API */

/**
 * Rebuild every string chain / template in `src`.
 * @returns {{pieces: object[], line: number, matcher: boolean}[]}
 */
export function extractChains(src) {
  const tokens = tokenizeJs(src);
  const chains = [];
  // `const t = window.lfT || …` and thin wrappers `const t = (zh,en,vi) => … lfT(…)`
  // (chatbot local-conversation fixtures) are aliases of lfT in this file.
  const aliases = new Set(LFT_NAMES);
  for (const m of String(src).matchAll(
    /\b([A-Za-z_$][\w$]*)\s*=\s*(?:window\.)?lfT\b/g,
  )) {
    aliases.add(m[1]);
  }
  for (const m of String(src).matchAll(
    /\b(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=\s*(?:async\s*)?\([^)]*\)\s*=>[\s\S]{0,240}?\.(?:lfT)\s*\(/g,
  )) {
    aliases.add(m[1]);
  }
  processRange(tokens, 0, tokens.length, (c) => chains.push(c), { aliases });
  return chains;
}

const MAX_VARIANTS = 24;

/**
 * Substitute holes. Returns shape groups: each group is one runtime shape of the
 * chain (all-holes-generic, or one combination of string-literal ternary branches)
 * with its `digit` and `latin` fills: [{shape, fills:[{text, mode}]}].
 */
export function substituteHoleShapes(pieces) {
  const holeIdx = pieces.map((p, i) => (p.hole ? i : -1)).filter((i) => i >= 0);
  const render = (pick, mode) => ({
    mode,
    text: pieces.map((p, i) => (p.hole ? pick(p, i) : p.lit)).join(""),
  });
  const fill = (word) => (p, i, combo) =>
    i in combo ? combo[i] : p.markup ? MARKUP_FILL : word;
  const fillsFor = (combo) => [
    render((p, i) => fill(HOLE_FILLS.digit)(p, i, combo), "digit"),
    render((p, i) => fill(HOLE_FILLS.latin)(p, i, combo), "latin"),
  ];
  const shapes = [];
  const branchHoles = holeIdx.filter((i) => pieces[i].branches.length);
  // A hole made of string-literal alternatives is expanded to those alternatives
  // only; a generic digit/Latin fill of it would invent a shape that never renders
  // (`${cond?` · 一次通过 ${x}`:''}` is either the clause or nothing, never `7`).
  if (!branchHoles.length) shapes.push({ shape: "holes", fills: fillsFor({}) });
  else {
    let combos = [{}];
    for (const hi of branchHoles) {
      const next = [];
      outer: for (const combo of combos) {
        for (const b of pieces[hi].branches) {
          next.push({ ...combo, [hi]: b });
          if (next.length >= MAX_VARIANTS) break outer;
        }
      }
      combos = next;
    }
    for (const combo of combos) {
      const fills = fillsFor(combo).map((f) => ({ ...f, mode: `branch-${f.mode}` }));
      shapes.push({ shape: "branch", fills });
    }
  }
  return shapes;
}

/** Flat list of every substituted text (digit + latin fills of every shape). */
export function substituteHoles(pieces) {
  const out = [];
  const seen = new Set();
  for (const sh of substituteHoleShapes(pieces)) {
    for (const f of sh.fills) {
      if (seen.has(f.text)) continue;
      seen.add(f.text);
      out.push(f);
    }
  }
  return out;
}

function decodeEntities(t) {
  return t
    .replace(/&nbsp;/g, " ")
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&amp;/g, "&");
}

/** DOM-level segments for a rebuilt string (text nodes + translated attrs). */
export function domSegments(text) {
  const s = String(text);
  if (!/<[a-zA-Z/][^<>]*>/.test(s)) return [s.trim()].filter(Boolean);
  const segs = [];
  for (const m of s.matchAll(/([\w-]+)\s*=\s*(["'])([^"']*)\2/g)) {
    if (ATTR_NAMES.has(m[1].toLowerCase())) segs.push(decodeEntities(m[3]).trim());
  }
  for (const part of s.split(/<[^<>]*>/)) {
    const t = decodeEntities(part).replace(/\s+/g, " ").trim();
    if (t) segs.push(t);
  }
  return segs.filter(Boolean);
}

/** Inline `<script>` bodies from HTML (no src). */
export function inlineScripts(html) {
  const out = [];
  const re = /<script\b([^>]*)>([\s\S]*?)<\/script>/gi;
  let m;
  while ((m = re.exec(html)) !== null) {
    if (/\bsrc\s*=/.test(m[1])) continue;
    if (/type\s*=\s*["'](?!module|text\/javascript|application\/javascript)/i.test(m[1])) continue;
    const before = html.slice(0, m.index + m[0].indexOf(m[2], m[0].indexOf(">") + 1));
    out.push({ code: m[2], lineOffset: before.split("\n").length - 1 });
  }
  return out;
}

/**
 * Check one source text. `translate(text)` should be the real lfTranslate.
 * @returns {{line:number,text:string,segment:string,mode:string}[]}
 */
export function checkSource(src, translate, opts = {}) {
  const userNonDisplay = opts.isNonDisplay || (() => false);
  // File names (`明细-${d}.csv`) are download names, not rendered chrome.
  const isNonDisplay = (seg) =>
    /\.(?:csv|json|md|txt|zip|png|svg|pdf|log)$/i.test(seg) || userNonDisplay(seg);
  const found = [];
  const seen = new Set();
  // Leftover Han in one DOM segment of one fill.
  const leftover = (fillText) => {
    const bad = [];
    for (const seg of domSegments(fillText)) {
      if (!HAN.test(seg) || isNonDisplay(seg)) continue;
      if (HAN.test(translate(seg))) bad.push(seg);
    }
    return bad;
  };
  for (const chain of extractChains(src)) {
    if (chain.matcher) continue;
    for (const shape of substituteHoleShapes(chain.pieces)) {
      if (!shape.fills.some((f) => HAN.test(f.text))) continue;
      const results = shape.fills.map((f) => ({ f, bad: leftover(f.text) }));
      // The digit and Latin fills model number-like and name-like holes. A shape is
      // untranslatable only when neither fill ends up fully Vietnamese (a `%s 分`
      // unit is clean for 7 but not for Foo; a `「%s」` name is the reverse).
      if (results.some((r) => r.bad.length === 0)) continue;
      const pick = results[0];
      for (const seg of pick.bad) {
        if (seen.has(seg)) continue;
        seen.add(seg);
        found.push({ line: chain.line, text: pick.f.text, segment: seg, mode: pick.f.mode });
      }
    }
  }
  return found;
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

/** Built/served JS + inline scripts. native-chat is Vite output (served), scanned when built. */
export function listServedJsFiles(repo) {
  const files = new Set();
  const web = join(repo, "web");
  const add = (p) => files.add(resolve(p));
  for (const name of safeReaddir(web)) {
    if (/\.js$/.test(name) && !/^i18n(-|$)/.test(name)) add(join(web, name));
  }
  for (const f of walk(join(web, "app"), (p) => p.endsWith(".js"))) add(f);
  for (const f of walk(join(web, "extensions"), (p) => /\.(js|mjs)$/.test(p))) add(f);
  const nativeChat = join(web, "native-chat");
  if (existsSync(nativeChat)) {
    for (const f of walkAll(nativeChat, (p) => /\.(js|mjs)$/.test(p))) add(f);
  }
  for (const f of walk(join(repo, "chatbot/src"), (p) => /\.(js|jsx|mjs)$/.test(p))) add(f);
  return [...files].sort();
}

function safeReaddir(d) {
  try {
    return readdirSync(d);
  } catch {
    return [];
  }
}

function walkAll(dir, pred, out = []) {
  for (const name of safeReaddir(dir)) {
    const p = join(dir, name);
    let st;
    try {
      st = statSync(p);
    } catch {
      continue;
    }
    if (st.isDirectory()) walkAll(p, pred, out);
    else if (pred(p)) out.push(p);
  }
  return out;
}

export function listInlineScriptHtml(repo) {
  const files = new Set();
  for (const f of walk(join(repo, "web"), (p) => p.endsWith(".html"))) files.add(resolve(f));
  for (const rel of ["chatbot/index.html", "chatbot/preview.html", "chatbot/public/preview.html"]) {
    const p = join(repo, rel);
    if (existsSync(p)) files.add(resolve(p));
  }
  return [...files].sort();
}

const DEFAULT_SKIP_PATH = (rel) =>
  /_test\.js$/i.test(rel) || /\.(test|spec)\.[jt]sx?$/i.test(rel) || /\/hui_fake_dom\.js$/i.test(rel);

/**
 * Scan the served JS of a repo.
 * @param {{repo:string, translate:(s:string)=>string, files?:string[], htmlFiles?:string[],
 *   skipPath?:(rel:string)=>boolean, isNonDisplay?:(s:string)=>boolean}} opts
 * @returns {{file:string,line:number,text:string,segment:string,mode:string}[]}
 */
export function findLeftoverAst(opts) {
  const repo = opts.repo;
  const translate = opts.translate;
  const skipPath = opts.skipPath || DEFAULT_SKIP_PATH;
  const files = opts.files || listServedJsFiles(repo);
  const htmlFiles = opts.htmlFiles || listInlineScriptHtml(repo);
  const out = [];
  const seen = new Set();
  const record = (rel, hits, lineOffset = 0) => {
    for (const h of hits) {
      if (seen.has(h.segment)) continue;
      seen.add(h.segment);
      out.push({ file: rel, line: h.line + lineOffset, text: h.text, segment: h.segment, mode: h.mode });
    }
  };
  for (const file of files) {
    const rel = relative(repo, file).replace(/\\/g, "/");
    if (skipPath(rel)) continue;
    let src;
    try {
      src = readFileSync(file, "utf8");
    } catch {
      continue;
    }
    record(rel, checkSource(src, translate, opts));
  }
  for (const file of htmlFiles) {
    const rel = relative(repo, file).replace(/\\/g, "/");
    if (skipPath(rel)) continue;
    let html;
    try {
      html = readFileSync(file, "utf8");
    } catch {
      continue;
    }
    for (const sc of inlineScripts(html)) {
      record(rel, checkSource(sc.code, translate, opts), sc.lineOffset);
    }
  }
  return out;
}

export function formatAstLeftovers(list) {
  return list
    .map((m) => `${m.file}:${m.line}: ${JSON.stringify(m.segment)} [ast:${m.mode}]`)
    .join("\n");
}
