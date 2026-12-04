const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const assert = require('node:assert/strict');
function localBundle() {
  const page = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  const modules = [...page.matchAll(/<script src="\/(app\.js|app\/[^"?]+\.js)(?:\?[^"]*)?"><\/script>/g)];
  return modules.map(([, file]) => fs.readFileSync(path.join(__dirname, file), 'utf8')).join('\n');
}
const bundle = process.argv[2] ? fs.readFileSync(process.argv[2], 'utf8') : localBundle();
function source(name) {
  const match = new RegExp('^function ' + name + '\\(', 'm').exec(bundle);
  assert(match, name);
  const tail = bundle.slice(match.index);
  const next = /\n(?:async )?function |\n(?:let|const) [A-Za-z]/.exec(tail);
  return next ? tail.slice(0, next.index) : tail;
}
function load(lang) {
  // lfT(zh, en, vi): pick by language the way web/i18n.js does for explicit copies.
  const context = { lfT: (zh, en, vi) => (lang === 'vi' ? vi || en || zh : lang === 'en' ? en || zh : zh) };
  vm.createContext(context);
  for (const name of ['runExecutionTargetLabel', 'runExecutionReasonText']) vm.runInContext(source(name), context);
  return context;
}
for (const [lang, cloud] of [['en', 'Cloud (platform)'], ['vi', 'Đám mây (nền tảng)']]) {
  const t = load(lang);
  assert.equal(t.runExecutionTargetLabel({}), '');
  assert.equal(t.runExecutionTargetLabel({ executionTarget: { mode: 'cloud' } }), cloud);
  assert.equal(t.runExecutionTargetLabel({ executionTarget: { mode: 'runner', runnerName: 'toan', runnerOs: 'linux', runnerVersion: '1.2.3' } }), 'toan (linux v1.2.3)');
  assert.equal(t.runExecutionTargetLabel({ executionTarget: { mode: 'runner', runnerId: 'r1' } }), 'r1');
}
const en = load('en');
assert.equal(en.runExecutionReasonText('Auto-routed to machine toan: Claude Code has no personal key on the platform but is logged in there'),
  'Auto-routed to machine toan: Claude Code has no personal key on the platform but is logged in there');
assert.match(en.runExecutionReasonText('Ignored project default machine toan: the machine is not shared with the project'), /Ignored project default machine toan: the machine is not shared with the project/);
const vi = load('vi');
assert.match(vi.runExecutionReasonText('Auto-routed to machine toan: Claude Code has no personal key on the platform but is logged in there'), /Đã tự động chuyển sang máy toan/);
assert.match(vi.runExecutionReasonText('Ignored personal default machine m1: the machine no longer exists'), /Bỏ qua máy mặc định cá nhân m1: máy này không còn tồn tại/);
const zh = load('zh');
assert.match(zh.runExecutionReasonText('Auto-routed to machine toan: Claude Code has no personal key on the platform but is logged in there'), /已自动路由到机器 toan/);
console.log('ok');
