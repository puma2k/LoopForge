#!/usr/bin/env node
/**
 * Unit tests for the AST leftover-Chinese pass.
 * Run: node --test scripts/i18n-vi-leftover-ast.test.mjs
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  checkSource,
  extractChains,
  findLeftoverAst,
  formatAstLeftovers,
} from "./i18n-vi-leftover-ast.mjs";

const HAN = /[\u3400-\u9fff]/;

describe("AST leftover pass", () => {
  it("passes when joined concat/template segments translate", () => {
    const dict = {
      "已选 %s 项": "Đã chọn %s mục",
      "共 %s 条": "Tổng %s mục",
    };
    const translate = (s) => {
      const t = String(s);
      if (dict[t]) return dict[t];
      for (const [k, v] of Object.entries(dict)) {
        if (!k.includes("%s")) continue;
        const parts = k.split("%s");
        if (t.startsWith(parts[0]) && t.endsWith(parts[1] || "")) {
          return v.replace("%s", t.slice(parts[0].length, t.length - (parts[1] || "").length));
        }
      }
      return t;
    };
    const src = `
      const a = '已选 ' + n + ' 项';
      const b = \`共 \${count} 条\`;
    `;
    assert.deepEqual(checkSource(src, translate), []);
  });

  it("fails when a joined runtime shape stays Chinese (must-fail)", () => {
    const translate = (s) => s; // identity — nothing translated
    const src = `const label = '已选 ' + n + ' 项';`;
    const hits = checkSource(src, translate);
    assert.ok(hits.length > 0, "expected leftover");
    assert.ok(hits.some((h) => HAN.test(h.segment)));
  });

  it("skips lfT / thin t() wrapper first args", () => {
    const translate = (s) => s;
    const src = `
      const t = (zh, en, vi) => (typeof window !== "undefined" && typeof window.lfT === "function" ? window.lfT(zh, en, vi) : zh);
      const title = t("把工作台首页打磨得更顺手", "Polish", "Hoàn thiện");
      const bare = "仍可见中文标签";
    `;
    const chains = extractChains(src);
    const matcherTitles = chains.filter((c) => c.matcher);
    assert.ok(
      matcherTitles.length >= 1,
      "t(...) first arg should be matcher-skipped",
    );
    const hits = checkSource(src, translate);
    assert.ok(
      hits.some((h) => h.segment.includes("仍可见中文")),
      `expected bare leftover, got ${formatAstLeftovers(hits)}`,
    );
    assert.equal(
      hits.some((h) => h.segment.includes("把工作台")),
      false,
      "lfT wrapper args must not be leftovers",
    );
  });

  it("findLeftoverAst scans a tiny repo fixture", () => {
    const dir = mkdtempSync(join(tmpdir(), "vi-ast-"));
    try {
      mkdirSync(join(dir, "web", "app"), { recursive: true });
      mkdirSync(join(dir, "chatbot", "src"), { recursive: true });
      writeFileSync(join(dir, "web", "ok.js"), `const x = "hello";\n`);
      writeFileSync(
        join(dir, "web", "app", "bad.js"),
        `el.textContent = '保存成功' + suffix;\n`,
      );
      const translate = (s) => s;
      const hits = findLeftoverAst({ repo: dir, translate });
      assert.ok(hits.some((h) => h.file.includes("bad.js")));
      assert.equal(
        hits.some((h) => h.file.includes("ok.js")),
        false,
      );
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
