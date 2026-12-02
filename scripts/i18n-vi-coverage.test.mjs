#!/usr/bin/env node
/**
 * Unit tests for i18n-vi-coverage extraction + translation simulation.
 * Run: node --test scripts/i18n-vi-coverage.test.mjs
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  createRuntimeTranslator,
  createTranslator,
  emptyFillIconChrome,
  extractConcatHanPieces,
  extractDisplayStrings,
  extractFragmentHanRuns,
  extractFromHtml,
  extractJoinSimulations,
  extractJsxText,
  detectLfTAliases,
  extractQuotedStrings,
  findMissing,
  isFullyTranslated,
  isHanRunKind,
  isIconChromeExpr,
  isPartialMangle,
  loadDict,
  normalizePlaceholders,
  resetRuntimeTranslatorCache,
  sampleFillsForPiece,
  splitJsxTextChunks,
  stripComments,
  ENGINE_LOG_FIXTURES,
  EVOLUTION_GO_FIXTURES,
  STANDALONE_I18N_PAGES,
  findUnwiredStandalonePages,
  findUnwiredChatbotPreviewPages,
  assertI18nShadowHook,
  inventoryAttachShadow,
  findClosedShadowWithoutObserve,
  findCssHanContent,
  findCssHanViolations,
  decodeCssEscapes,
  findGoHanViolations,
  extractGoHanLiterals,
  GO_HAN_ALLOWLIST,
  parseCheckSelection,
  parseLangSelection,
  findUnitFragmentLeftovers,
  CHECK_NAMES,
} from "./i18n-vi-coverage.mjs";

describe("stripComments", () => {
  it("removes line and block comments but keeps string bodies", () => {
    const src = `
      // 中文注释
      const a = "可见中文";
      /* 块注释中文 */
      const b = '也可见';
    `;
    const out = stripComments(src);
    assert.equal(out.includes("中文注释"), false);
    assert.equal(out.includes("块注释中文"), false);
    assert.equal(out.includes("可见中文"), true);
    assert.equal(out.includes("也可见"), true);
  });
});

describe("extractQuotedStrings", () => {
  it("finds Chinese in quotes and templates", () => {
    const src = `
      const a = "保存成功";
      const b = \`共 \${n} 条\`;
      console.log("调试中文");
    `;
    const found = extractQuotedStrings(stripComments(src));
    const texts = found.map((f) => f.raw);
    assert.ok(texts.some((t) => t.includes("保存成功")));
    assert.ok(texts.some((t) => t.includes("共") && t.includes("条")));
    assert.equal(
      texts.some((t) => t.includes("调试中文")),
      false,
      "console.log should be skipped",
    );
  });

  it("skips first args of lfT and thin t() wrappers (locale SOURCE keys)", () => {
    const src = `
      const t = (zh, en, vi) => (typeof window !== "undefined" && typeof window.lfT === "function" ? window.lfT(zh, en, vi) : zh);
      const title = t("把工作台首页打磨得更顺手", "Polish", "Hoàn thiện");
      const bare = "仍可见中文标签";
      throw new Error(lfT("终端连接失败", "fail", "lỗi"));
      const summary = lfT("%s 个文件待上传", "%s files", "%s tệp").replace("%s", n);
    `;
    const aliases = detectLfTAliases(src);
    assert.ok(aliases.has("lfT"));
    assert.ok(aliases.has("t"), "thin wrapper alias");
    const texts = new Set(extractDisplayStrings(src).map((p) => p.text));
    assert.ok(texts.has("仍可见中文标签"));
    assert.equal(texts.has("把工作台首页打磨得更顺手"), false);
    assert.equal(texts.has("终端连接失败"), false);
    assert.equal(texts.has("%s 个文件待上传"), false);
    assert.equal(texts.has("个文件待上传"), false);
  });
});

describe("extractFromHtml", () => {
  it("pulls text nodes and aria/title attrs", () => {
    const html = `<button title="关闭" aria-label="搜索模型">保存</button>`;
    const parts = extractFromHtml(html).map((p) => p.text);
    assert.deepEqual(new Set(parts), new Set(["关闭", "搜索模型", "保存"]));
  });
});

describe("js attr-only literals (title=/aria-label=)", () => {
  it("extracts bare DOM attr values from title=\"…\" JS strings", () => {
    const src = `const title=missing?' title="请在个人配置中填写 API Key"':'';`;
    const parts = extractDisplayStrings(src);
    const texts = new Set(parts.map((p) => p.text));
    assert.ok(
      texts.has("请在个人配置中填写 API Key"),
      `expected bare attr value, got ${JSON.stringify([...texts])}`,
    );
  });

  it("fails coverage when only the title=\"…\" wrapper key exists", () => {
    const dict = {
      'title="请在个人配置中填写 API Key"':
        'title="Vui lòng điền API Key trong Cài đặt cá nhân"',
    };
    const { translate } = createTranslator(dict);
    assert.equal(
      isFullyTranslated('title="请在个人配置中填写 API Key"', translate),
      true,
    );
    assert.equal(
      isFullyTranslated("请在个人配置中填写 API Key", translate),
      false,
      "bare DOM title must not be covered by the wrapped title=\"…\" key alone",
    );
  });
});

describe("normalizePlaceholders", () => {
  it("collapses ${…} / {x} / {{x}}", () => {
    assert.equal(normalizePlaceholders("共 ${n} 条"), "共 %s 条");
    assert.equal(normalizePlaceholders("你好 {name}"), "你好 %s");
    assert.equal(normalizePlaceholders("标题 {{issue.title}}"), "标题 %s");
  });
});

describe("createTranslator + isFullyTranslated", () => {
  const dict = {
    保存: "Lưu",
    保存成功: "Đã lưu",
    关闭: "Đóng",
    共: "Tổng",
    条: "",
    无法加载工作区执行机器: "Không thể tải máy thực thi của workspace",
  };
  const { translate } = createTranslator(dict);

  it("exact key hits", () => {
    assert.equal(translate("保存成功"), "Đã lưu");
    assert.equal(isFullyTranslated("保存成功", translate), true);
  });

  it("fragment coverage for composites", () => {
    // 关闭 has only 2 Han → exact match only (still covered).
    assert.equal(isFullyTranslated("关闭", translate), true);
    // Longer key (≥3 Han) applies as a fragment when embedded with ASCII only around it.
    assert.equal(isFullyTranslated("[retry] 无法加载工作区执行机器", translate), true);
  });

  it("reports uncovered Chinese", () => {
    assert.equal(isFullyTranslated("尚未翻译的句子啊", translate), false);
  });

  it("covers placeholder-normalized templates when fragments exist", () => {
    // exact "共 %s 条" not in dict; fragments 共 (≥1 but need ≥3 Han — 共 is 1)
    // So this may still be uncovered unless whole string in dict — document behavior.
    const t = "共 %s 条";
    // 共 and 条 are short; without dict entry stays Han → uncovered is OK for test of negative path
    // Add a full key:
    const dict2 = { ...dict, "共 %s 条": "Tổng %s mục" };
    const { translate: tr2 } = createTranslator(dict2);
    assert.equal(isFullyTranslated(t, tr2), true);
  });

  it("covers runtime-interpolated %s samples via printf patterns", () => {
    const dict2 = {
      ...dict,
      "给%s起个名字": "Đặt tên cho %s",
      "%s内容": "Nội dung %s",
      规则: "Quy tắc",
      Skill: "Skill",
    };
    const { translate: tr2 } = createTranslator(dict2);
    assert.equal(tr2("给规则起个名字"), "Đặt tên cho Quy tắc");
    assert.equal(isFullyTranslated("给规则起个名字", tr2), true);
    assert.equal(tr2("Skill内容"), "Nội dung Skill");
    assert.equal(isFullyTranslated("Skill内容", tr2), true);
    assert.equal(isFullyTranslated("给Skill起个名字", tr2), true);
  });

  it("covers evolution title with Han prefs slot (PR #8 punct/printf regression)", () => {
    const key = "点击调整优化优先级、汇总周期与分析模型（当前：%s）";
    const vi =
      "Nhấp để chỉnh ưu tiên tối ưu, chu kỳ tổng hợp và mô hình phân tích (hiện tại: %s)";
    const dict2 = {
      ...dict,
      [key]: vi,
      "减少 Token": "Giảm Token",
      "减少工具调用": "Giảm gọi công cụ",
    };
    const { translate: tr2 } = createTranslator(dict2);
    const raw =
      "点击调整优化优先级、汇总周期与分析模型（当前：P1 减少 Token > P2 减少工具调用）";
    const out = tr2(raw);
    assert.equal(/[\u3400-\u9fff]/.test(out), false, out);
    assert.match(out, /Nhấp để chỉnh ưu tiên tối ưu/);
    assert.match(out, /Giảm Token/);
    assert.equal(isFullyTranslated(raw, tr2), true);
  });

  it("does not treat collapse of %s stubs as covered (创建%s → 创建)", () => {
    const dict2 = {
      ...dict,
      创建: "Tạo",
      规则: "Quy tắc",
    };
    const { translate: tr2 } = createTranslator(dict2);
    // Old collapse path: 创建%s → stub 创建 → Tạo (false covered). Must stay uncovered.
    assert.equal(isFullyTranslated("创建%s", tr2), false);
    assert.equal(isFullyTranslated("创建规则", tr2), false);
  });

  it("covers 创建%s / 创建规则 when printf key exists", () => {
    const dict2 = {
      ...dict,
      "创建%s": "Tạo %s",
      规则: "Quy tắc",
      创建规则: "Tạo quy tắc",
    };
    const { translate: tr2 } = createTranslator(dict2);
    assert.equal(tr2("创建规则"), "Tạo quy tắc");
    // printf on the template leaves "%s" but no Han → covered
    assert.equal(tr2("创建%s"), "Tạo %s");
    assert.equal(isFullyTranslated("创建%s", tr2), true);
    assert.equal(isFullyTranslated("创建规则", tr2), true);
  });
});

describe("icon/spinner chrome empty-fill", () => {
  it("detects *Icon / spinner / glyph / ic / icon exprs", () => {
    assert.equal(isIconChromeExpr("huiIcon('lock')"), true);
    assert.equal(isIconChromeExpr("botIcon('plus')"), true);
    assert.equal(isIconChromeExpr("pcIcon('folder')"), true);
    assert.equal(isIconChromeExpr("obsIcon('trace')"), true);
    assert.equal(isIconChromeExpr("credentialSpinner(13)"), true);
    assert.equal(isIconChromeExpr("credentialGlyph('lock',13)"), true);
    assert.equal(isIconChromeExpr("skillhubLamp('ok')"), true);
    assert.equal(isIconChromeExpr("icon('history')"), true);
    assert.equal(isIconChromeExpr("ic('pencil')"), true);
    assert.equal(isIconChromeExpr("flowPalette.icon('x',12)"), true);
    assert.equal(isIconChromeExpr("escapeHTML(kind)"), false);
    assert.equal(isIconChromeExpr("statusText(status)"), false);
  });

  it("emptyFillIconChrome strips chrome holes only", () => {
    assert.equal(
      emptyFillIconChrome("${huiIcon('lock')}只读 · 可直接在本项目使用"),
      "只读 · 可直接在本项目使用",
    );
    assert.equal(
      emptyFillIconChrome("${credentialSpinner(13)}正在校验令牌有效性与权限…"),
      "正在校验令牌有效性与权限…",
    );
    assert.equal(
      emptyFillIconChrome("${huiIcon('plus')}创建${escapeHTML(kind)}"),
      "创建${escapeHTML(kind)}",
    );
    assert.equal(
      emptyFillIconChrome("${botIcon('plus')}开始添加"),
      "开始添加",
    );
    assert.equal(
      emptyFillIconChrome("${ic('pencil')}编辑属性"),
      "编辑属性",
    );
    assert.equal(
      emptyFillIconChrome("${icon('history')}旧版会话"),
      "旧版会话",
    );
  });

  it("sampleFillsForPiece empty-fills leading %s+Han only with iconPrefix", () => {
    assert.deepEqual(
      sampleFillsForPiece("%s只读 · 可直接在本项目使用", { iconPrefix: true }),
      ["只读 · 可直接在本项目使用"],
    );
    assert.deepEqual(
      sampleFillsForPiece("%s 打开代码编辑器编写脚本", { iconPrefix: true }),
      [],
      "spaced hole is not per-piece empty-filled (emptyFillIconChrome handles it)",
    );
    assert.deepEqual(
      sampleFillsForPiece("%s 个加入申请", { iconPrefix: true }),
      [],
      "number placeholder must not become bare 个加入申请",
    );
    assert.deepEqual(
      sampleFillsForPiece("打开项目 %s", { iconPrefix: true }),
      [],
      "non-leading %s must not INTERP-fill under iconPrefix",
    );
    assert.equal(
      sampleFillsForPiece("%s只读 · 可直接在本项目使用").includes(
        "只读 · 可直接在本项目使用",
      ),
      false,
      "without iconPrefix, do not empty-fill (label probes use INTERP_SAMPLES)",
    );
    assert.equal(
      sampleFillsForPiece("创建%s", { iconPrefix: true }).includes("创建"),
      false,
      "label suffix hole must not empty-fill to stub 创建",
    );
  });

  it("extractDisplayStrings probes bare Chinese after icon chrome", () => {
    const src = `
      actions = \`<span class="asset-badge is-ro">\${huiIcon('lock')}只读 · 可直接在本项目使用</span>\`;
      btn = \`<button>\${huiIcon('plus')}安装到本项目</button>\`;
      line = \`<p>\${credentialSpinner(13)}正在校验令牌有效性与权限…</p>\`;
      guide = \`<button>\${botIcon('plus')}开始添加</button>\`;
      send = \`<button>\${botIcon('send')}试发给原发送者</button>\`;
      menu = \`<button>\${ic('pencil')}编辑属性</button>\`;
      foot = \`<button>\${icon('history')}旧版会话</button>\`;
      script = \`<span>\${flowPalette.icon('code',14)} 打开代码编辑器编写脚本</span>\`;
      count = \`<span>\${paIcon('user',12)}<span>\${n} 个加入申请</span></span>\`;
    `;
    const parts = extractDisplayStrings(src);
    const texts = new Set(parts.map((p) => p.text));
    assert.ok(
      texts.has("只读 · 可直接在本项目使用"),
      `expected bare 只读…, got ${JSON.stringify([...texts])}`,
    );
    assert.ok(
      texts.has("安装到本项目"),
      `expected bare 安装到本项目, got ${JSON.stringify([...texts])}`,
    );
    assert.ok(
      texts.has("正在校验令牌有效性与权限…"),
      `expected bare 正在校验…, got ${JSON.stringify([...texts])}`,
    );
    assert.ok(
      texts.has("开始添加"),
      `expected bare 开始添加 after botIcon, got ${JSON.stringify([...texts])}`,
    );
    assert.ok(
      texts.has("试发给原发送者"),
      `expected bare 试发给原发送者, got ${JSON.stringify([...texts])}`,
    );
    assert.ok(
      texts.has("编辑属性"),
      `expected bare 编辑属性 after ic, got ${JSON.stringify([...texts])}`,
    );
    assert.ok(
      texts.has("旧版会话"),
      `expected bare 旧版会话 after icon, got ${JSON.stringify([...texts])}`,
    );
    assert.ok(
      texts.has("打开代码编辑器编写脚本"),
      `expected bare 打开… after spaced flowPalette.icon, got ${JSON.stringify([...texts])}`,
    );
    assert.equal(
      parts.some(
        (p) =>
          p.text === "个加入申请" &&
          /icon-empty$/.test(String(p.kind)),
      ),
      false,
      "icon-empty must not strip number hole into bare 个加入申请",
    );
    assert.ok(
      texts.has("%s 个加入申请") || [...texts].some((t) => /个加入申请/.test(t) && t.includes("%s")),
      `expected %s 个加入申请 kept, got ${JSON.stringify([...texts])}`,
    );
  });

  it("pref-key alone does not cover bare icon text (must-fail)", () => {
    const dict = {
      "%s只读 · 可直接在本项目使用": "%s chỉ đọc · có thể dùng trực tiếp trong dự án này",
      "%s安装到本项目": "%s Cài vào dự án này",
      "%s开始添加": "%s Bắt đầu thêm",
      "%s试发给原发送者": "%s Gửi thử cho người gửi gốc",
      "%s编辑属性": "%s Chỉnh thuộc tính",
      "%s旧版会话": "%s Phiên cũ",
    };
    const { translate } = createTranslator(dict);
    assert.equal(isFullyTranslated("只读 · 可直接在本项目使用", translate), false);
    assert.equal(isFullyTranslated("安装到本项目", translate), false);
    assert.equal(isFullyTranslated("正在校验令牌有效性与权限…", translate), false);
    assert.equal(isFullyTranslated("开始添加", translate), false);
    assert.equal(isFullyTranslated("试发给原发送者", translate), false);
    assert.equal(isFullyTranslated("编辑属性", translate), false);
    assert.equal(isFullyTranslated("旧版会话", translate), false);
  });
});

describe("extractDisplayStrings samples for ${…}", () => {
  it("emits sample-filled variants for template interpolations", () => {
    const src = `
      const kind = assetKindLabel();
      el.placeholder = \`给\${escapeHTML(kind)}起个名字\`;
      el.setAttribute("aria-label", \`\${escapeHTML(kind)}内容\`);
    `;
    const parts = extractDisplayStrings(src, { isHtml: false });
    const texts = new Set(parts.map((p) => p.text));
    assert.ok(texts.has("给%s起个名字") || [...texts].some((t) => t.includes("起个名字")));
    assert.ok(
      [...texts].some((t) => t === "给规则起个名字" || t === "给Skill起个名字"),
      `expected sample fills, got ${JSON.stringify([...texts])}`,
    );
  });

  it("probes multi-hole label templates without all-same compounds", () => {
    const src = `
      const label = assetKindLabel();
      btn.textContent = \`\${huiIcon('plus')}创建\${escapeHTML(kind)}\`;
      count.innerHTML = \`\${scope==='shared'?'共享':'本项目'}\${escapeHTML(assetKindLabel())}\`;
      if(!await afConfirm({message:\`确认删除\${label}「\${item.name}」？此操作不可恢复。\`}))return;
    `;
    const parts = extractDisplayStrings(src, { isHtml: false });
    const texts = new Set(parts.map((p) => p.text));
    assert.ok(
      [...texts].some((t) => t === "创建规则" || t === "创建技能"),
      `expected 创建规则 sample, got ${JSON.stringify([...texts])}`,
    );
    assert.ok(
      texts.has("本项目规则") || texts.has("共享规则"),
      `expected 本项目/共享规则 sample, got ${JSON.stringify([...texts])}`,
    );
    assert.ok(
      [...texts].some((t) => /确认删除规则「Foo」/.test(t)),
      `expected confirm sample with Foo name, got ${JSON.stringify([...texts])}`,
    );
    assert.equal(
      [...texts].some((t) => t === "规则创建规则"),
      false,
      "must not emit all-same multi-hole compound 规则创建规则",
    );
  });
});

describe("extractDisplayStrings integration", () => {
  it("splits HTML-in-JS templates into display pieces", () => {
    const src = `
      root.innerHTML = \`<div class="x" title="关闭"><b>保存成功</b><p>尚未翻译的句子啊</p></div>\`;
    `;
    const parts = extractDisplayStrings(src, { isHtml: false });
    const texts = parts.map((p) => p.text);
    assert.ok(texts.includes("关闭"));
    assert.ok(texts.includes("保存成功"));
    assert.ok(texts.includes("尚未翻译的句子啊"));
  });

  it("reads HTML file text and attrs", () => {
    const html = `<!doctype html><title>工作台</title><button aria-label="全局导航">进入</button>`;
    const parts = extractDisplayStrings(html, { isHtml: true });
    const texts = new Set(parts.map((p) => p.text));
    assert.ok(texts.has("工作台") || [...texts].some((t) => t.includes("工作台")));
    assert.ok(texts.has("全局导航"));
    assert.ok(texts.has("进入"));
  });
});

describe("concat / hole-adjacent / partial-translation coverage", () => {
  it("extracts Chinese pieces from string concat", () => {
    const src = `toast('执行机器已离线，请启动机器或更改默认'+x);`;
    const pieces = extractConcatHanPieces(src).map((p) => p.raw);
    assert.ok(
      pieces.some((t) => t.includes("执行机器已离线，请启动机器或更改默认")),
      `expected concat piece, got ${JSON.stringify(pieces)}`,
    );
    const texts = new Set(extractDisplayStrings(src).map((p) => p.text));
    assert.ok(
      texts.has("执行机器已离线，请启动机器或更改默认"),
      `expected display concat, got ${JSON.stringify([...texts])}`,
    );
  });

  it("extracts hole-adjacent Han runs from templates", () => {
    const src = "const s = `${n} 台在线机器可用`;";
    const texts = new Set(extractDisplayStrings(src).map((p) => p.text));
    assert.ok(
      texts.has("%s 台在线机器可用") || texts.has("${n} 台在线机器可用"),
      `expected normalized template, got ${JSON.stringify([...texts])}`,
    );
    assert.ok(
      texts.has("台在线机器可用"),
      `expected bare Han run 台在线机器可用, got ${JSON.stringify([...texts])}`,
    );
  });

  it("fails when 云端池 only partially translates (Cloud池)", () => {
    const dict = {
      云端: "Cloud",
      "云端池 %s 台在线": "Nhóm đám mây %s máy trực tuyến",
      台在线: " máy trực tuyến",
    };
    const { translate } = createTranslator(dict);
    assert.equal(translate("云端池"), "Cloud池");
    assert.equal(isFullyTranslated("云端池", translate), false);
    const src = "parts.push(`云端池 ${n} 台在线`);";
    const texts = new Set(extractDisplayStrings(src).map((p) => p.text));
    assert.ok(texts.has("云端池"), `expected 云端池 run, got ${JSON.stringify([...texts])}`);
    assert.equal(isFullyTranslated("云端池", translate), false);
  });

  it("extracts nested template Chinese (删除 Bot)", () => {
    const src =
      "return `${manage?`<button>${botIcon('trash')}删除 Bot</button>`:''}`;";
    const quoted = extractQuotedStrings(src);
    assert.ok(
      quoted.some((q) => q.raw.includes("删除 Bot")),
      `expected nested template with 删除 Bot, got ${JSON.stringify(quoted.map((q) => q.raw))}`,
    );
  });

  it("extractFragmentHanRuns unions hole + mixed-script probes", () => {
    assert.deepEqual(
      new Set(extractFragmentHanRuns("云端池 %s 台在线")),
      new Set(["台在线", "云端池"]),
    );
    assert.ok(extractFragmentHanRuns("Runner 有可用更新").includes("有可用更新"));
  });
});

describe("join simulation + engine fixtures", () => {
  it("simulates parts.push + parts.join(' · ') for runner load", () => {
    const src = `
function runnerLoadHTML(runner){
  const parts=[];
  if(runner.load){
    parts.push(\`运行中 \${Number(runner.load.runningRuns)||0}\`);
    parts.push(limit>0?\`已占 \${Number(runner.load.occupiedRuns)||0} / \${limit}\`:'不限');
    if(runner.load.queuedRuns>0)parts.push(\`排队 \${Number(runner.load.queuedRuns)}\`);
  }
  return parts.length?parts.join(' · '):'';
}
`;
    const joins = extractJoinSimulations(src);
    assert.ok(
      joins.some((j) => j.kind === "join-sim" && /已占|不限/.test(j.raw)),
      `expected join-sim with 已占/不限, got ${JSON.stringify(joins)}`,
    );
  });

  it("translates runner join, duration, and engine log fixtures", () => {
    const dict = loadDict();
    const { translate } = createTranslator(dict);
    for (const fix of [
      "运行中 0 · 已占 7 / 10",
      "运行中 0 · 不限",
      "18 分",
      "（等待 15.6m）",
      "执行 4.3h · 端到端 64.6h（等待 15.6m）",
      "Bash 完成",
      "执行器退出 0",
      "子 LOOP 已启动",
      "正在执行子 LOOP child-1",
    ]) {
      const out = translate(fix);
      assert.equal(
        isFullyTranslated(fix, translate),
        true,
        `fixture still Chinese after translate: ${JSON.stringify(fix)} => ${JSON.stringify(out)}`,
      );
      assert.equal(
        /[\u3400-\u9fff]/.test(out),
        false,
        `translated fixture still has Han: ${JSON.stringify(fix)} => ${JSON.stringify(out)}`,
      );
    }
  });

  it("does not carve 正在执行子 LOOP via 正在%s%s%s (single-Han slots)", () => {
    const dict = {
      ...loadDict(),
      "正在%s%s%s": "Đang %s %s %s",
      行: "Dòng ",
      "子 LOOP": "Sub-LOOP",
      "正在执行子 LOOP %s": "Đang chạy Sub-LOOP %s",
      "子 LOOP 已启动": "LOOP con đã khởi động",
    };
    const { translate } = createTranslator(dict);
    const activity = translate("正在执行子 LOOP child-9");
    assert.equal(activity, "Đang chạy Sub-LOOP child-9");
    assert.equal(/执|行|正在/.test(activity), false, activity);
    assert.equal(translate("子 LOOP 已启动"), "LOOP con đã khởi động");
    assert.equal(/已启动|Sub-LOOP 已/.test(translate("子 LOOP 已启动")), false);
  });
});

describe("JSX text / template / concat extraction", () => {
  const jsxTexts = (src) => extractJsxText(stripComments(src)).map((p) => p.text);
  const displayTexts = (src, opts = { isJsx: true }) =>
    extractDisplayStrings(src, opts).map((p) => p.text);

  it("1. single-line JSX text node", () => {
    const src = "<span>下载诊断</span>";
    assert.ok(jsxTexts(src).includes("下载诊断"));
    assert.ok(displayTexts(src).includes("下载诊断"));
    const jsx = extractJsxText(src);
    assert.equal(jsx[0].kind, "jsx");
    assert.equal(typeof jsx[0].index, "number");
  });

  it("2. multiline JSX text (newlines around the copy)", () => {
    const src = "<button onClick={go}>\n  批准本次操作\n</button>";
    assert.deepEqual(jsxTexts(src), ["批准本次操作"]);
    assert.ok(displayTexts(src).includes("批准本次操作"));
    const frag = "<>\n  批准本次操作\n</>";
    assert.deepEqual(jsxTexts(frag), ["批准本次操作"]);
    assert.ok(displayTexts(frag).includes("批准本次操作"));
  });

  it("collapses internal whitespace across lines", () => {
    const src = "<p>\n   停止回复、调用取消\n   或等待超时后。\n</p>";
    assert.deepEqual(jsxTexts(src), ["停止回复、调用取消 或等待超时后。"]);
  });

  it("3. template literal with ${x} normalizes to %s", () => {
    const src = "const s = `模型 ${x}`;";
    const quoted = extractQuotedStrings(src);
    assert.ok(quoted.some((q) => q.kind === "template" && q.raw === "模型 ${x}"));
    const texts = displayTexts(src, {});
    assert.ok(
      texts.includes("模型 %s") || texts.some((t) => t.includes("模型")),
      JSON.stringify(texts),
    );
    assert.ok(texts.includes("模型 %s"), JSON.stringify(texts));
  });

  it("4. string concat piece keeps its trailing separator", () => {
    const src = "const s = '本轮未完成 · '+x;";
    assert.ok(extractConcatHanPieces(src).some((p) => p.raw === "本轮未完成 · "));
    const parts = extractDisplayStrings(src);
    assert.ok(parts.some((p) => p.kind === "concat" && p.text === "本轮未完成 ·"));
    assert.ok(displayTexts(src, {}).some((t) => t.includes("本轮未完成")));
  });

  it("5. JSX text interrupted by an expression ({port})", () => {
    const src = "<span>原生预览 · {port}</span>";
    assert.deepEqual(jsxTexts(src), ["原生预览 ·"]);
    assert.ok(displayTexts(src).includes("原生预览 ·"));
    const unfinished = "<span>本轮未完成 · {message.unfinished}</span>";
    assert.deepEqual(jsxTexts(unfinished), ["本轮未完成 ·"]);
  });

  it("6. interleaved text and expressions emit every Han piece", () => {
    const src = "<p>改动较大，仅展示前 {MAX_LINES} 行（共 {rows.length} 行）。</p>";
    assert.deepEqual(jsxTexts(src), ["改动较大，仅展示前", "行（共", "行）。"]);
    const texts = displayTexts(src);
    assert.ok(texts.some((t) => t.includes("改动较大")));
    assert.ok(texts.some((t) => t.includes("行（共")));
    assert.ok(texts.includes("行）。"));
  });

  it("does not treat expression islands or JS as text", () => {
    assert.deepEqual(jsxTexts('<b>{ok ? "是" : "否"}</b>'), []);
    assert.deepEqual(jsxTexts("<b>{items.map((i) => <i key={i}>x</i>)}</b>"), []);
    assert.deepEqual(jsxTexts("<b>{a.map((x) => { return {k: 1}; })} 好的呢</b>"), ["好的呢"]);
    // Arrow function bodies are not JSX text.
    assert.deepEqual(jsxTexts('const f = (a) => a < 3 ? "中文" : "";'), []);
    // `n > 4` inside an attr expression must not leak the attr tail.
    const attr =
      '<Sel searchable={n > 4} searchPlaceholder="搜索项目" />\n<span>选择项目</span>';
    assert.deepEqual(jsxTexts(attr), ["选择项目"]);
  });

  it("text after a conditional JSX child is still seen (stray close brace)", () => {
    const src = "<div>{open && <b>x</b>} 更多内容 </div>";
    assert.deepEqual(jsxTexts(src), ["更多内容"]);
  });

  it("splitJsxTextChunks is brace-depth and quote aware", () => {
    assert.deepEqual(splitJsxTextChunks("a {b} c {d({e:1})} f"), ["a ", " c ", " f"]);
    assert.deepEqual(splitJsxTextChunks('x {"}"} y'), ["x ", " y"]);
    assert.deepEqual(splitJsxTextChunks("x {unclosed y"), ["x "]);
  });
});

describe("JSX / concat pieces need full translation (not hanRunOnly)", () => {
  it("classifies only *-han-run kinds as substring probes", () => {
    assert.equal(isHanRunKind("jsx"), false);
    assert.equal(isHanRunKind("concat"), false);
    assert.equal(isHanRunKind("quote"), false);
    assert.equal(isHanRunKind("template"), false);
    assert.equal(isHanRunKind("concat-han-run"), true);
    assert.equal(isHanRunKind("template-han-run"), true);
    assert.equal(isHanRunKind("html-in-js-text-han-run"), true);
    assert.equal(isHanRunKind("quote-sample-han-run"), true);
  });

  const pieces = [
    "下载诊断",
    "批准本次操作",
    "原生预览 ·",
    "本轮未完成 ·",
    "改动较大，仅展示前",
    "行（共",
    "行）。",
  ];

  it("is NOT fully translated without dict entries", () => {
    const { translate } = createTranslator({});
    for (const t of pieces) {
      assert.equal(isFullyTranslated(t, translate), false, t);
    }
  });

  it("is fully translated once the dict has the pieces", () => {
    const dict = {
      下载诊断: "Tải chẩn đoán",
      批准本次操作: "Phê duyệt thao tác này",
      "原生预览 ·": "Xem trước gốc ·",
      "本轮未完成 ·": "Lượt này chưa xong ·",
      "改动较大，仅展示前": "Thay đổi lớn, chỉ hiển thị",
      "行（共": "dòng (tổng",
      "行）。": "dòng).",
    };
    const { translate } = createTranslator(dict);
    for (const t of pieces) {
      assert.equal(isFullyTranslated(t, translate), true, t);
    }
  });

  it("findMissing reports jsx/concat pieces from a file and clears them with a dict", () => {
    const dir = mkdtempSync(join(tmpdir(), "vi-cov-"));
    try {
      mkdirSync(join(dir, "chatbot/src"), { recursive: true });
      const file = join(dir, "chatbot/src/Demo.jsx");
      writeFileSync(
        file,
        [
          "export const A = () => (",
          "  <div>",
          "    <button>",
          "      批准本次操作",
          "    </button>",
          "    <span>原生预览 · {port}</span>",
          "  </div>",
          ");",
          "const s = '本轮未完成 · ' + x;",
          "",
        ].join("\n"),
      );
      const run = (dict) =>
        findMissing({ repo: dir, dict, files: [file], scanGo: false }).missing.filter(
          (m) => m.file === "chatbot/src/Demo.jsx",
        );
      const missing = run({});
      const byText = new Map(missing.map((m) => [m.text, m]));
      assert.equal(byText.get("批准本次操作")?.kind, "jsx");
      assert.equal(byText.get("批准本次操作")?.line, 3);
      assert.equal(byText.get("原生预览 ·")?.kind, "jsx");
      assert.equal(byText.get("本轮未完成 ·")?.kind, "concat");
      assert.equal(
        run({
          批准本次操作: "Phê duyệt",
          "原生预览 ·": "Xem trước ·",
          "本轮未完成 ·": "Chưa xong ·",
          "本轮未完成 · ": "Chưa xong · ",
        }).length,
        0,
      );
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe("tool completion with detail (ENGINE_LOG_FIXTURES)", () => {
  const detailFixtures = ['UpdateTodos 完成: {"x":1}', "GetMcpTools 完成: []"];

  it("lists detail fixtures", () => {
    for (const f of detailFixtures) assert.ok(ENGINE_LOG_FIXTURES.includes(f), f);
  });

  it("findMissing reports them while the dict lacks `%s 完成: %s`", () => {
    const { missing } = findMissing({ dict: {}, files: [], scanGo: false });
    for (const f of detailFixtures) {
      assert.ok(
        missing.some((m) => m.text === f && m.kind === "fixture"),
        `expected ${f} in missing`,
      );
    }
  });

  it("clears once the dict has the printf key", () => {
    const dict = { "%s 完成: %s": "%s xong: %s" };
    const { missing } = findMissing({ dict, files: [], scanGo: false });
    for (const f of detailFixtures) {
      assert.equal(
        missing.some((m) => m.text === f),
        false,
        `${f} should be covered by %s 完成: %s`,
      );
    }
  });
});

/**
 * Round-4 root causes (must FAIL on empty/partial dict, PASS on real runtime):
 * 1. Simulator ≠ web/i18n.js runtime
 * 2. han-run "untouched" exemption without filled-parent proof
 * 3. Ternary / fallback Chinese inside `${…}` not extracted
 * 4. Printf key ≠ DOM text node (`近几次灰度数据%s` vs bare `近几次灰度数据`)
 */
describe("runtime audit fixtures (root causes 1–4)", () => {
  const HAN = /[\u3400-\u9fff]/;

  it("1: createRuntimeTranslator matches web/i18n.js (主目标 uncovered without key)", () => {
    const dict = {
      // Simulator historically treated short fragments loosely; runtime needs ≥3 Han
      // or an exact key. 主目标 alone must stay Chinese without a dict entry.
    };
    const sim = createTranslator({ ...dict, 主目标: "mục tiêu chính" }).translate;
    const rtEmpty = createRuntimeTranslator({ dict: {} }).translate;
    assert.equal(HAN.test(rtEmpty("主目标")), true, "runtime empty dict leaves 主目标");
    assert.equal(HAN.test(rtEmpty("P1 主目标")), true);
    // With the key present, runtime cleans it.
    const rt = createRuntimeTranslator({
      dict: { 主目标: "mục tiêu chính", "P1 主目标": "P1 mục tiêu chính" },
    }).translate;
    assert.equal(HAN.test(rt("主目标")), false);
    assert.equal(HAN.test(rt("P1 主目标")), false);
    assert.equal(HAN.test(sim("主目标")), false);
  });

  it("2: untouched han-run fails without its own key (parent proof no longer exempts)", () => {
    const dict = {
      "近几次灰度数据%s": "Dữ liệu thử hẹp gần đây %s",
      查看近几次灰度数据面板: "Xem bảng dữ liệu thử hẹp gần đây",
      // bare run intentionally missing
    };
    const { translate } = createTranslator(dict);
    assert.equal(
      isFullyTranslated("近几次灰度数据", translate, {
        hanRunOnly: true,
        parentTexts: ["近几次灰度数据%s"],
      }),
      false,
      "printf sibling must NOT prove bare DOM text",
    );
    assert.equal(
      isFullyTranslated("近几次灰度数据", translate, {
        hanRunOnly: true,
        parentTexts: ["查看近几次灰度数据面板"],
      }),
      false,
      "filled parent alone must NOT prove bare han-run (Round 5)",
    );
    const dict2 = {
      ...dict,
      近几次灰度数据: "Dữ liệu thử hẹp gần đây",
    };
    const tr2 = createTranslator(dict2).translate;
    assert.equal(
      isFullyTranslated("近几次灰度数据", tr2, {
        hanRunOnly: true,
        parentTexts: ["查看近几次灰度数据面板"],
      }),
      true,
      "own key covers the bare run",
    );
    assert.equal(isPartialMangle("近几次灰度数据", translate), false);
  });

  it("3: extractDisplayStrings pulls ternary / fallback Chinese inside ${…}", () => {
    const real = [
      "actionHTML = `<button>${v.current || primaryAsset.readOnly ? '版本历史' : '选择版本回滚'}</button>`;",
      "const body = `${rows||'<div class=\"kb-line-note\">还没有版本记录；首次发布或回滚时会把当前正文记为基线 v1。</div>'}`;",
      "h3 = `<h3>${activeFile ? '本次修改的文件' : edits.length ? '最近修改的文件（Chatbot / 手动）' : '本次修改的文件'}</h3>`;",
    ].join("\n");
    const texts = new Set(extractDisplayStrings(real).map((p) => p.text));
    assert.ok(texts.has("版本历史"), `got ${JSON.stringify([...texts])}`);
    assert.ok(texts.has("选择版本回滚"), `got ${JSON.stringify([...texts])}`);
    assert.ok(
      [...texts].some((t) => t.includes("还没有版本记录")),
      `empty-state missing: ${JSON.stringify([...texts])}`,
    );
    assert.ok(texts.has("本次修改的文件"));
    assert.ok(texts.has("最近修改的文件（Chatbot / 手动）"));
  });

  it("4: bare 版本与回滚 / 近几次灰度数据 need own keys (printf %s alone insufficient)", () => {
    const printfOnly = {
      "版本与回滚%s": "Phiên bản & khôi phục%s",
      "近几次灰度数据%s": "Dữ liệu thử hẹp gần đây %s",
    };
    const rt = createRuntimeTranslator({ dict: printfOnly }).translate;
    assert.equal(HAN.test(rt("版本与回滚")), true);
    assert.equal(HAN.test(rt("近几次灰度数据")), true);
    assert.equal(HAN.test(rt("版本与回滚 · v2")), false);
    assert.equal(HAN.test(rt("近几次灰度数据3")), false);
    const full = createRuntimeTranslator({
      dict: {
        ...printfOnly,
        版本与回滚: "Phiên bản & khôi phục",
        近几次灰度数据: "Dữ liệu thử hẹp gần đây",
      },
    }).translate;
    assert.equal(HAN.test(full("版本与回滚")), false);
    assert.equal(HAN.test(full("近几次灰度数据")), false);
  });

  it("repo runtime coverage is clean after Round 5 dict", () => {
    resetRuntimeTranslatorCache();
    const { missing } = findMissing({ scanGo: false });
    assert.equal(
      missing.length,
      0,
      missing
        .slice(0, 15)
        .map((m) => `${m.file}:${m.line} ${JSON.stringify(m.text)}`)
        .join("\n"),
    );
  });

  it("EN runtime coverage is clean", () => {
    resetRuntimeTranslatorCache();
    const { missing } = findMissing({ scanGo: false, lang: "en" });
    assert.equal(
      missing.length,
      0,
      missing
        .slice(0, 15)
        .map((m) => `${m.file}:${m.line} ${JSON.stringify(m.text)}`)
        .join("\n"),
    );
  });
});

describe("standalone pages must load boot.js + i18n.js", () => {
  it("lists the shipped UI pages from the task inventory", () => {
    assert.deepEqual(
      [...STANDALONE_I18N_PAGES].sort(),
      [
        "bot-approve.html",
        "bot-bind.html",
        "gongfeng-oauth-done.html",
        "index.html",
        "login.html",
        "vscode.html",
      ].sort(),
    );
  });

  it("fails when a shipped page omits boot.js or i18n.js (must-fail)", () => {
    const dir = mkdtempSync(join(tmpdir(), "vi-wire-"));
    try {
      mkdirSync(join(dir, "web"), { recursive: true });
      for (const name of STANDALONE_I18N_PAGES) {
        const wired =
          name === "bot-approve.html"
            ? `<html><script src="/bot-approve.js"></script></html>`
            : `<html><script src="/boot.js"></script><script src="/i18n.js"></script></html>`;
        writeFileSync(join(dir, "web", name), wired);
      }
      const bad = findUnwiredStandalonePages(dir);
      assert.equal(bad.length, 1);
      assert.equal(bad[0].file, "web/bot-approve.html");
      assert.deepEqual(bad[0].missing, ["boot.js", "i18n.js"]);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("passes on the real repo pages after wiring", () => {
    assert.deepEqual(findUnwiredStandalonePages(), []);
  });
});

describe("Round 5: han-run fixture + Go evolution chrome", () => {
  const HAN = /[\u3400-\u9fff]/;

  it("han-run without key must FAIL under real lfTranslate", () => {
    const rt = createRuntimeTranslator({
      dict: {
        "本机 Chromium": "Chromium máy cục bộ",
        // bare 本机 intentionally missing
      },
    }).translate;
    assert.equal(HAN.test(rt("本机")), true);
    assert.equal(
      isFullyTranslated("本机", rt, {
        hanRunOnly: true,
        parentTexts: ["本机 Chromium"],
      }),
      false,
      "parent proof without ALLOWLIST_HAN_RUNS must fail",
    );
  });

  it("evolution Go fixtures translate clean under real lfTranslate", () => {
    resetRuntimeTranslatorCache();
    const { translate } = createRuntimeTranslator();
    for (const fix of EVOLUTION_GO_FIXTURES) {
      const out = translate(fix);
      assert.equal(
        HAN.test(out),
        false,
        `${JSON.stringify(fix)} => ${JSON.stringify(out)}`,
      );
      assert.match(out, /lần|thất bại|Mẫu|phát lại|gần đây|Thành công|Đang/i);
    }
  });

  it("findMissing reports evolution Go fixtures when dict lacks them", () => {
    const { missing } = findMissing({ dict: {}, files: [], scanGo: false });
    for (const fix of [
      "最近 1 次 · 一次成功，未发现异常",
      "上次优化失败 · 样本 run-x 不可回放：当前仅支持未绑定代码仓库的历史回放，Git / MR 流程暂不支持",
    ]) {
      assert.ok(
        missing.some((m) => m.text === fix && m.kind === "fixture"),
        `expected fixture ${fix}`,
      );
    }
  });

  it("workbench ternary branches are extracted as real DOM labels", () => {
    const src = `
      fold.innerHTML = \`<span data-credential-fold-label>\${open?'收起':'编辑'}</span>\`;
      tip = \`<span>\${github?'使用访问令牌':'配置 '+escapeHTML(kind.short)}</span>\`;
      meta = \`<span>\${version?'版本':'构建'}</span>\`;
    `;
    const texts = new Set(extractDisplayStrings(src).map((p) => p.text));
    assert.ok(texts.has("收起"), [...texts]);
    assert.ok(texts.has("编辑"), [...texts]);
    assert.ok(texts.has("版本"), [...texts]);
    assert.ok(texts.has("构建"), [...texts]);
    assert.ok(texts.has("使用访问令牌"), [...texts]);
  });
});

describe("parseCheckSelection --only/--skip", () => {
  it("defaults to all checks", () => {
    assert.deepEqual(parseCheckSelection([]), [...CHECK_NAMES]);
    assert.ok(CHECK_NAMES.includes("units"));
  });

  it("honors --only and --skip", () => {
    assert.deepEqual(parseCheckSelection(["--only=shadow,css"]), ["shadow", "css"]);
    assert.deepEqual(
      parseCheckSelection(["--skip=ast,strings"]),
      CHECK_NAMES.filter((n) => n !== "ast" && n !== "strings"),
    );
  });
});

describe("parseLangSelection + unit fragment probes", () => {
  it("defaults to both languages; honors --lang", () => {
    assert.deepEqual(parseLangSelection([]), ["vi", "en"]);
    assert.deepEqual(parseLangSelection(["--lang=en"]), ["en"]);
    assert.deepEqual(parseLangSelection(["--lang=vi"]), ["vi"]);
  });

  it("unit probes translate clean under VI and EN", () => {
    resetRuntimeTranslatorCache();
    assert.deepEqual(findUnitFragmentLeftovers({ lang: "vi" }), []);
    assert.deepEqual(findUnitFragmentLeftovers({ lang: "en" }), []);
  });

  it("createRuntimeTranslator(lang=en) uses LF_I18N_EN", () => {
    resetRuntimeTranslatorCache();
    const { translate, lang } = createRuntimeTranslator({ lang: "en" });
    assert.equal(lang, "en");
    assert.equal(/[\u3400-\u9fff]/.test(translate("7 项")), false);
    assert.match(translate("7 项"), /items?/i);
  });
});

describe("shadow hook + closed-root inventory", () => {
  it("passes when web/i18n.js patches attachShadow and exposes lfI18nObserve", () => {
    assert.deepEqual(assertI18nShadowHook(), []);
  });

  it("fails when the hook is missing (must-fail fixture)", () => {
    const dir = mkdtempSync(join(tmpdir(), "vi-shadow-"));
    try {
      mkdirSync(join(dir, "web"), { recursive: true });
      writeFileSync(join(dir, "web", "i18n.js"), "window.lfTranslate = s => s;\n");
      const bad = assertI18nShadowHook(dir);
      assert.ok(bad.some((m) => /attachShadow/.test(m)));
      assert.ok(bad.some((m) => /lfI18nObserve/.test(m)));
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("flags closed attachShadow without nearby lfI18nObserve", () => {
    const dir = mkdtempSync(join(tmpdir(), "vi-closed-"));
    try {
      mkdirSync(join(dir, "web"), { recursive: true });
      mkdirSync(join(dir, "chatbot", "src"), { recursive: true });
      writeFileSync(
        join(dir, "web", "i18n.js"),
        `Element.prototype.attachShadow = function(){}; window.lfI18nObserve = () => {};\n`,
      );
      writeFileSync(
        join(dir, "web", "bad.js"),
        `host.attachShadow({ mode: "closed" });\n`,
      );
      writeFileSync(
        join(dir, "web", "good.js"),
        `const r = host.attachShadow({ mode: "closed" }); window.lfI18nObserve(r);\n`,
      );
      writeFileSync(
        join(dir, "chatbot", "src", "open.js"),
        `host.attachShadow({ mode: "open" });\n`,
      );
      assert.equal(findClosedShadowWithoutObserve(dir).length, 1);
      assert.equal(findClosedShadowWithoutObserve(dir)[0].file, "web/bad.js");
      assert.ok(inventoryAttachShadow(dir).some((s) => !s.closed));
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe("css Han content:", () => {
  it("passes on empty/attr/var content without Han", () => {
    const src = `
      .a::before { content: ""; }
      .b::after { content: attr(data-title); }
      .c::before { content: var(--mark); }
      /* content: "中文注释"; */
    `;
    assert.deepEqual(findCssHanContent(src, { file: "x.css" }), []);
  });

  it("fails on raw Han and CSS unicode escapes", () => {
    const src = `
      .a::before { content: "中文"; }
      .b::after { content: "\\4E2D\\6587"; }
    `;
    const hits = findCssHanContent(src, { file: "x.css" });
    assert.equal(hits.length, 2, JSON.stringify(hits));
    assert.equal(decodeCssEscapes("\\4E2D"), "中");
  });

  it("repo CSS scan is clean", () => {
    assert.deepEqual(findCssHanViolations(), []);
  });
});

describe("go Han allowlist", () => {
  it("exports GO_HAN_ALLOWLIST with reasoned entries", () => {
    assert.ok(GO_HAN_ALLOWLIST.length > 0);
    assert.ok(GO_HAN_ALLOWLIST.every((e) => e.file && e.reason));
  });

  it("allowlisted clarify matchers are not violations", () => {
    const dir = mkdtempSync(join(tmpdir(), "vi-go-ok-"));
    try {
      mkdirSync(join(dir, "internal", "httpapi"), { recursive: true });
      writeFileSync(
        join(dir, "internal", "httpapi", "bot_clarify.go"),
        `package httpapi\nvar x = "结束澄清"\n`,
      );
      assert.deepEqual(findGoHanViolations(dir), []);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("fails on new user-visible Chinese outside the allowlist", () => {
    const dir = mkdtempSync(join(tmpdir(), "vi-go-bad-"));
    try {
      mkdirSync(join(dir, "internal", "httpapi"), { recursive: true });
      writeFileSync(
        join(dir, "internal", "httpapi", "runs.go"),
        `package httpapi\nconst msg = "运行已完成，请查看详情"\n`,
      );
      const hits = findGoHanViolations(dir);
      assert.equal(hits.length, 1);
      assert.equal(hits[0].file, "internal/httpapi/runs.go");
      assert.match(hits[0].text, /运行已完成/);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("extractGoHanLiterals finds string/raw/rune Han", () => {
    const src = `
      // "注释中文"
      var a = "可见中文"
      var b = \`原始中文\`
      var c = '字'
    `;
    const texts = extractGoHanLiterals(src).map((x) => x.text);
    assert.deepEqual(new Set(texts), new Set(["可见中文", "原始中文", "字"]));
  });
});

describe("chatbot preview wiring exception", () => {
  it("allows CSP preview without i18n when title is locale-aware and non-Han", () => {
    assert.deepEqual(findUnwiredChatbotPreviewPages(), []);
  });

  it("fails when a preview mentions i18n without loading it and has Han title", () => {
    const dir = mkdtempSync(join(tmpdir(), "vi-prev-"));
    try {
      mkdirSync(join(dir, "chatbot", "public"), { recursive: true });
      writeFileSync(
        join(dir, "chatbot", "public", "preview.html"),
        `<!doctype html><html><head><title>页面预览</title></head>
         <body><!-- needs i18n.js --><script>/* boot.js */</script></body></html>`,
      );
      const bad = findUnwiredChatbotPreviewPages(dir);
      assert.equal(bad.length, 1);
      assert.ok(bad[0].missing.includes("i18n.js"));
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
