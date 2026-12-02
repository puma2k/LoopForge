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

  it("translates Go-sourced #/evolution summary + failure notes", async () => {
    const { window } = await viPage("<!doctype html><html><body></body></html>");
    try {
      const cases = [
        "最近 1 次 · 一次成功，未发现异常",
        "最近 1 次 · 返工后成功",
        "最近 1 次 · 运行失败",
        "最近 1 次 · 进行中",
        "最近 1 次 · SOP 检测发现效率问题",
        "上次优化失败 · 样本 run-x 不可回放：当前仅支持未绑定代码仓库的历史回放，Git / MR 流程暂不支持",
        "上次优化失败 · 样本 run-x 不可回放：当前仅支持未绑定代码仓库的历史回放，Git / …",
      ];
      for (const s of cases) {
        const out = window.lfTranslate(s);
        assert.equal(HAN.test(out), false, `${s} => ${out}`);
      }
      assert.match(
        window.lfTranslate("最近 1 次 · 一次成功，未发现异常"),
        /Thành công lần đầu|không thấy bất thường/i,
      );
      assert.match(
        window.lfTranslate(
          "上次优化失败 · 样本 run-x 不可回放：当前仅支持未绑定代码仓库的历史回放，Git / MR 流程暂不支持",
        ),
        /Lần tối ưu trước thất bại|Mẫu run-x|không phát lại/i,
      );
    } finally {
      window.close();
    }
  });

  it("translates open shadow text + placeholder + aria-label, including later nodes", async () => {
    const { window, document } = await viPage(
      "<!doctype html><html><body></body></html>",
    );
    try {
      assert.equal(typeof window.lfI18nObserve, "function");
      const probe = "提示词";
      const expect = window.lfTranslate(probe);
      assert.equal(HAN.test(expect), false, expect);

      const host = document.createElement("div");
      document.body.appendChild(host);
      const shadow = host.attachShadow({ mode: "open" });
      const span = document.createElement("span");
      span.textContent = probe;
      const input = document.createElement("input");
      input.setAttribute("placeholder", probe);
      input.setAttribute("aria-label", probe);
      shadow.append(span, input);
      await new Promise((r) => window.setTimeout(r, 0));
      if (HAN.test(span.textContent || "")) window.lfI18nObserve(shadow);
      await new Promise((r) => window.setTimeout(r, 0));

      assert.equal(span.textContent, expect);
      assert.equal(input.getAttribute("placeholder"), expect);
      assert.equal(input.getAttribute("aria-label"), expect);

      const later = document.createElement("span");
      later.textContent = probe;
      shadow.appendChild(later);
      await new Promise((r) => window.setTimeout(r, 0));
      if (HAN.test(later.textContent || "")) window.lfI18nObserve(shadow);
      await new Promise((r) => window.setTimeout(r, 0));
      assert.equal(later.textContent, expect);

      const frag = document.createDocumentFragment();
      const closed = document.createElement("span");
      closed.textContent = probe;
      frag.appendChild(closed);
      window.lfI18nObserve(frag);
      assert.equal(closed.textContent, expect);
    } finally {
      window.close();
    }
  });

  it("translates SOP evolution trend chrome + version drawer sample HTML", async () => {
    const html = `<!doctype html><html><body>
      <section id="evoSopSample">
        <button type="button" title="查看历史版本对比并一键回滚到指定版本">版本与回滚 · v2</button>
        <span class="evo-sop-rank is-p1">P1 主目标</span>
        <div class="evo-sop-seg" role="group" aria-label="趋势数据范围">
          <button type="button" data-evo-sop-scope="versions">历史正式版本</button>
          <button type="button" data-evo-sop-scope="gray">近几次灰度数据<span>3</span></button>
        </div>
        <table><thead><tr><th>版本回滚</th></tr></thead>
          <tbody><tr><td><button type="button">选择版本回滚</button></td></tr></tbody>
        </table>
        <h3>本次修改的文件</h3>
        <h3>最近修改的文件（Chatbot / 手动）</h3>
        <div class="evo-sop-kpi-val"><b>136.3</b><small>次</small></div>
        <input type="search" aria-label="搜索问题" placeholder="搜索报错、角色、规则或关键词…" value="">
      </section>
      <aside id="evoDrawerSample">
        <header>
          <h2>Kỹ sư code (Cursor)</h2>
          <p class="sub">角色 · 当前 未登记</p>
        </header>
        <div class="kb-caption">版本 · 0 · 自治级别 L1 只报告</div>
        <div class="kb-line-note">还没有版本记录；首次发布或回滚时会把当前正文记为基线 v1。</div>
      </aside>
    </body></html>`;
    const { window, document } = await viPage(html);
    try {
      await new Promise((r) => window.setTimeout(r, 0));
      const left = leftoverHan(document.body);
      assert.deepEqual(
        left.slice(0, 25),
        [],
        `leftover Han in SOP/drawer sample:\n${left.slice(0, 25).join("\n")}`,
      );
      const sop = document.querySelector("#evoSopSample");
      assert.match(sop.textContent, /Phiên bản|khôi phục|mục tiêu chính|thử hẹp/i);
      assert.match(sop.textContent, /136\.3\s*lần/);
      assert.doesNotMatch(sop.textContent, /thời gian/);
      const search = sop.querySelector('input[type="search"]');
      assert.equal(HAN.test(search.getAttribute("placeholder") || ""), false);
      assert.equal(HAN.test(search.getAttribute("aria-label") || ""), false);
      const drawer = document.querySelector("#evoDrawerSample");
      assert.match(drawer.textContent, /chưa đăng ký|mức tự chủ|baseline|phiên bản/i);
      assert.equal(HAN.test(drawer.textContent), false);
    } finally {
      window.close();
    }
  });
});
