#!/usr/bin/env node
/**
 * Runtime DOM tests for web/i18n.js in Vietnamese mode.
 * Covers static index.html (incl. hidden + ATTRS), mutations, and the
 * evolution printf / punctuation regression from PR #8.
 *
 * Run: node --test scripts/i18n-vi-runtime.test.mjs
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import vm from "node:vm";

const __dirname = dirname(fileURLToPath(import.meta.url));
const REPO = resolve(__dirname, "..");
const require = createRequire(join(REPO, "webtest", "package.json"));
const { JSDOM } = require("jsdom");

const HAN = /[\u3400-\u9fff]/;
const ATTRS = [
  "placeholder",
  "title",
  "alt",
  "aria-label",
  "aria-placeholder",
  "aria-description",
  "aria-roledescription",
  "data-tip",
  "data-tooltip",
  "data-title",
];

/** Regions where leftover Han is intentional (user/editor/log content). */
const SKIP_LEFTOVER =
  '[data-i18n-skip],.monaco-editor,.xterm,.log-line,.run-log,[contenteditable="true"]';

async function viPage(html) {
  const dom = new JSDOM(html, {
    runScripts: "outside-only",
    url: "http://127.0.0.1/",
  });
  const { document, window } = dom.window;
  document.documentElement.dataset.lang = "vi";
  document.documentElement.lang = "vi";
  const ctx = dom.getInternalVMContext();
  for (const file of ["i18n-vi.js", "i18n.js"]) {
    new vm.Script(readFileSync(join(REPO, "web", file), "utf8"), {
      filename: file,
    }).runInContext(ctx);
  }
  // i18n.js walks on DOMContentLoaded / when body exists — ensure observer ran.
  await new Promise((r) => window.setTimeout(r, 0));
  return { window, document, dom };
}

function leftoverHan(root) {
  const left = [];
  const nodes = [root, ...root.querySelectorAll("*")];
  for (const el of nodes) {
    if (el.closest?.(SKIP_LEFTOVER)) continue;
    // User markdown body text may stay Chinese; attrs on it must not.
    const inMd = el.closest?.(".markdown-body");
    if (!inMd) {
      for (const node of el.childNodes) {
        if (node.nodeType === 3 && HAN.test(node.nodeValue || "")) {
          left.push(node.nodeValue.trim());
        }
      }
    }
    for (const name of ATTRS) {
      const value = el.getAttribute?.(name);
      if (value && HAN.test(value)) left.push(`${name}="${value}"`);
    }
  }
  return left;
}

describe("i18n runtime VI apply", () => {
  it("translates static index.html incl. hidden attrs and PRE chrome", async () => {
    const html = readFileSync(join(REPO, "web", "index.html"), "utf8");
    // boot.js is skipped; inject data-lang like boot would.
    const { window, document } = await viPage(html);
    try {
      const preview = document.querySelector("#reqMarkdownPreview");
      assert.ok(preview, "reqMarkdownPreview missing");
      assert.equal(preview.hasAttribute("hidden"), true);
      assert.equal(preview.getAttribute("aria-label"), "Xem trước mô tả yêu cầu");

      const rev = document.querySelector("#revisionDiff");
      assert.ok(rev);
      assert.match(rev.textContent, /phiên bản|diff/i);
      assert.equal(HAN.test(rev.textContent), false);

      const token = document.querySelector("#bindToken");
      assert.ok(token);
      assert.equal(token.textContent, "Đang tạo…");

      // Broad static sweep: no Han left in chrome text/attrs (except skip regions).
      const left = leftoverHan(document.body);
      assert.deepEqual(
        left.slice(0, 20),
        [],
        `leftover Han in static DOM (showing up to 20):\n${left.slice(0, 20).join("\n")}`,
      );
    } finally {
      window.close();
    }
  });

  it("translates textContent / setAttribute / evolution title mutations", async () => {
    const { window, document } = await viPage(
      "<!doctype html><html><body><div id='host'></div></body></html>",
    );
    try {
      const host = document.querySelector("#host");
      const span = document.createElement("span");
      span.id = "bindToken";
      span.textContent = "…";
      host.appendChild(span);
      await new Promise((r) => window.setTimeout(r, 0));

      span.textContent = "生成中…";
      await new Promise((r) => window.setTimeout(r, 0));
      assert.equal(span.textContent, "Đang tạo…");

      const btn = document.createElement("button");
      host.appendChild(btn);
      btn.setAttribute("aria-label", "需求描述预览");
      btn.setAttribute(
        "title",
        "点击调整优化优先级、汇总周期与分析模型（当前：P1 减少 Token > P2 减少工具调用）",
      );
      await new Promise((r) => window.setTimeout(r, 0));
      assert.equal(btn.getAttribute("aria-label"), "Xem trước mô tả yêu cầu");
      const title = btn.getAttribute("title") || "";
      assert.equal(HAN.test(title), false, title);
      assert.match(title, /Nhấp|ưu tiên|hiện tại/i);
      assert.match(title, /Giảm Token/);

      // innerHTML path (evolution row chrome)
      host.innerHTML = `<button type="button" class="evo-sop-pref-trigger" title="点击调整优化优先级、汇总周期与分析模型（当前：P1 减少 Token > P2 减少工具调用）">x</button>`;
      await new Promise((r) => window.setTimeout(r, 0));
      const evoTitle =
        host.querySelector(".evo-sop-pref-trigger")?.getAttribute("title") || "";
      assert.equal(HAN.test(evoTitle), false, evoTitle);
      assert.match(evoTitle, /Nhấp|ưu tiên/i);

      // Direct lfTranslate regression fixture
      const out = window.lfTranslate(
        "点击调整优化优先级、汇总周期与分析模型（当前：P1 减少 Token > P2 减少工具调用）",
      );
      assert.equal(HAN.test(out), false, out);
      assert.match(out, /Nhấp để chỉnh ưu tiên tối ưu/);
      assert.doesNotMatch(out, /点击调整/);
    } finally {
      window.close();
    }
  });

  it("translates PRE textContent mutation (revision modal)", async () => {
    const { window, document } = await viPage(
      '<!doctype html><html><body><pre id="revisionDiff">选择一个历史版本查看差异。</pre></body></html>',
    );
    try {
      const pre = document.querySelector("#revisionDiff");
      assert.equal(HAN.test(pre.textContent), false);
      pre.textContent = "选择一个历史版本，查看和当前的差异。";
      await new Promise((r) => window.setTimeout(r, 0));
      assert.equal(HAN.test(pre.textContent), false, pre.textContent);
      assert.match(pre.textContent, /phiên bản/i);
    } finally {
      window.close();
    }
  });
});
