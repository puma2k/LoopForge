#!/usr/bin/env node
/**
 * Shadow-DOM + CSS overlay stamp coverage for web/i18n.js.
 * Run: node i18n_shadow_test.js
 */
const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');
const { createRequire } = require('module');

const root = __dirname;
const requireWebtest = createRequire(path.join(root, '../webtest/package.json'));
const { JSDOM } = requireWebtest('jsdom');

async function loadI18n(lang = 'vi') {
  const dom = new JSDOM('<!doctype html><html><body><div id="host"></div></body></html>', {
    url: 'http://127.0.0.1/',
    runScripts: 'outside-only',
  });
  const { document, window } = dom.window;
  document.documentElement.dataset.lang = lang;
  document.documentElement.lang = lang;
  const ctx = dom.getInternalVMContext();
  for (const file of [lang === 'vi' ? 'i18n-vi.js' : 'i18n-en.js', 'i18n.js']) {
    new vm.Script(fs.readFileSync(path.join(root, file), 'utf8'), { filename: file }).runInContext(ctx);
  }
  await new Promise(r => window.setTimeout(r, 0));
  return { window, document, dom };
}

(async () => {
  const { window, document } = await loadI18n('vi');
  const host = document.querySelector('#host');

  // Open shadow root created after i18n boot (attachShadow patch).
  const widget = document.createElement('div');
  host.appendChild(widget);
  const shadow = widget.attachShadow({ mode: 'open' });
  shadow.innerHTML = `
    <label for="prompt">提示词</label>
    <textarea id="prompt" aria-label="提示词" placeholder="到点后助手要做的事，原文执行。例如：给能确定仓库的 backlog 绑仓库；没把握的标 ignored。"></textarea>
    <button type="button">＋ 引用项目资产</button>
    <p>提示词和引用资产由共享任务版本维护</p>
  `;
  await new Promise(r => window.setTimeout(r, 0));

  const label = shadow.querySelector('label');
  const area = shadow.querySelector('textarea');
  const btn = shadow.querySelector('button');
  const note = shadow.querySelector('p');
  assert.ok(label && area && btn && note, 'shadow nodes present');
  assert.equal(/[\u3400-\u9fff]/.test(label.textContent), false, `label still Han: ${label.textContent}`);
  assert.equal(/[\u3400-\u9fff]/.test(area.getAttribute('aria-label') || ''), false, area.getAttribute('aria-label'));
  assert.equal(/[\u3400-\u9fff]/.test(area.getAttribute('placeholder') || ''), false, area.getAttribute('placeholder'));
  assert.equal(/[\u3400-\u9fff]/.test(btn.textContent), false, `button still Han: ${btn.textContent}`);
  assert.equal(/[\u3400-\u9fff]/.test(note.textContent), false, `note still Han: ${note.textContent}`);
  assert.match(label.textContent, /Prompt|prompt/i);

  // Late mutation inside an observed shadow root.
  const late = document.createElement('span');
  late.textContent = '范围';
  late.setAttribute('aria-label', '范围');
  shadow.appendChild(late);
  await new Promise(r => window.setTimeout(r, 0));
  assert.equal(late.textContent, 'Phạm vi');
  assert.equal(late.getAttribute('aria-label'), 'Phạm vi');

  // CSS overlay hosts: stamp data-title then translate.
  const thumb = document.createElement('div');
  thumb.className = 'collab-image-thumb is-broken';
  const compose = document.createElement('div');
  compose.className = 'ai-compose-box is-dragging';
  host.appendChild(thumb);
  host.appendChild(compose);
  await new Promise(r => window.setTimeout(r, 0));
  assert.ok(thumb.getAttribute('data-title'), 'thumb stamped');
  assert.ok(compose.getAttribute('data-title'), 'compose stamped');
  assert.equal(/[\u3400-\u9fff]/.test(thumb.getAttribute('data-title') || ''), false, thumb.getAttribute('data-title'));
  assert.equal(/[\u3400-\u9fff]/.test(compose.getAttribute('data-title') || ''), false, compose.getAttribute('data-title'));
  assert.match(thumb.getAttribute('data-title'), /hình|ảnh|image/i);
  assert.match(compose.getAttribute('data-title'), /Thả|tải|upload|drop/i);

  // lfI18nObserve explicit opt-in.
  const closedHost = document.createElement('div');
  host.appendChild(closedHost);
  const manual = document.createElement('div');
  manual.textContent = '图片无法加载';
  closedHost.appendChild(manual);
  window.lfI18nObserve(closedHost);
  await new Promise(r => window.setTimeout(r, 0));
  assert.equal(/[\u3400-\u9fff]/.test(manual.textContent), false, manual.textContent);

  console.log('i18n shadow ok');
  window.close();
})().catch(err => {
  console.error(err);
  process.exit(1);
});
