// Runtime UI translation. The app renders Chinese copy directly; in English
// or Vietnamese mode this layer rewrites text nodes and a few attributes as
// they appear, using the zh→locale dictionary in i18n-en.js / i18n-vi.js.
(() => {
  // Close over document: jsdom MutationObserver callbacks leave the VM global
  // scope, so a bare `document` lookup can be undefined there.
  const doc = document;
  const root = doc.documentElement;
  const lang = root.dataset.lang === 'en' ? 'en' : 'vi';
  window.lfLang = () => lang;
  window.lfSetLang = next => {
    const value = next === 'en' ? 'en' : 'vi';
    const current = root.dataset.lang === 'en' ? 'en' : 'vi';
    if (value === current || root.classList.contains('lang-leaving')) return;
    try { localStorage.setItem('loopforge.lang', value); } catch { /* A blocked store keeps the previous language after reload. */ }
    const groups = [...doc.querySelectorAll('.lang-switch')];
    for (const group of groups) {
      group.querySelectorAll('[data-lang-value]').forEach(btn => {
        const on = btn.dataset.langValue === value;
        btn.classList.toggle('active', on);
        btn.setAttribute('aria-checked', String(on));
      });
    }
    const reduce = matchMedia('(prefers-reduced-motion: reduce)').matches;
    if (reduce) { location.reload(); return; }
    try { sessionStorage.setItem('loopforge.lang.motion', 'in'); } catch { /* Fade-in is skipped when the flag cannot be stored. */ }
    root.classList.add('lang-leaving');
    let done = false;
    const finish = () => { if (!done) { done = true; location.reload(); } };
    const indicator = groups[0]?.querySelector(':scope > [data-sliding-indicator]');
    if (indicator) {
      indicator.addEventListener('transitionend', event => {
        if (event.target === indicator && (event.propertyName === 'transform' || event.propertyName === 'width')) finish();
      });
    }
    setTimeout(finish, 560);
  };

  const dict = (lang === 'vi' ? window.LF_I18N_VI : window.LF_I18N_EN) || {};
  window.lfT = (zh, en, vi) => {
    if (lang === 'vi') return vi || dict[zh] || en || zh;
    return en || dict[zh] || zh;
  };

  function bindLangSwitch() {
    const current = root.dataset.lang === 'en' ? 'en' : 'vi';
    doc.querySelectorAll('.lang-switch').forEach(group => {
      group.querySelectorAll('[data-lang-value]').forEach(btn => {
        const on = btn.dataset.langValue === current;
        btn.classList.toggle('active', on);
        btn.setAttribute('aria-checked', String(on));
        btn.tabIndex = on ? 0 : -1;
        if (btn.dataset.langBound) return;
        btn.dataset.langBound = '1';
        btn.addEventListener('click', () => window.lfSetLang(btn.dataset.langValue));
      });
      if (!group.dataset.langKeys) {
        group.dataset.langKeys = '1';
        group.addEventListener('keydown', event => {
          if (event.altKey || event.ctrlKey || event.metaKey || !['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
          const buttons = [...group.querySelectorAll('[data-lang-value]')];
          if (!buttons.length) return;
          event.preventDefault();
          const index = Math.max(0, buttons.findIndex(btn => btn.classList.contains('active')));
          const nextIndex = event.key === 'Home' ? 0 : event.key === 'End' ? buttons.length - 1 : (index + (event.key === 'ArrowRight' ? 1 : -1) + buttons.length) % buttons.length;
          buttons[nextIndex].focus();
          buttons[nextIndex].click();
        });
      }
      window.AgentFlowSlidingTabs?.mount(group, { activeSelector: '.active', auto: true, compact: true, cacheKey: group.id || 'lang-switch' });
    });
  }
  function finishLangEnter() {
    if (!root.classList.contains('lang-enter')) return;
    try { sessionStorage.removeItem('loopforge.lang.motion'); } catch { /* The flag only skips the splash on the next load. */ }
    const shell = doc.querySelector('.app-shell, .login-card');
    const clear = () => root.classList.remove('lang-enter', 'lang-shown');
    requestAnimationFrame(() => requestAnimationFrame(() => {
      root.classList.add('lang-shown');
      if (!shell) { clear(); return; }
      shell.addEventListener('transitionend', event => {
        if (event.target === shell && event.propertyName === 'opacity') clear();
      });
      setTimeout(clear, 700);
    }));
  }
  function startLangMotion() {
    bindLangSwitch();
    finishLangEnter();
  }
  if (doc.readyState === 'loading') doc.addEventListener('DOMContentLoaded', startLangMotion, { once: true });
  else startLangMotion();

  // HAN detects source text that still needs translation (Han + CJK punctuation).
  // HAN_CHARS filters dictionary values: only reject entries that still contain real Han,
  // so Vietnamese/English values that keep a CJK period/quote are still usable.
  const HAN_CHARS = /[\u3400-\u9fff]/;
  const HAN = /[\u3400-\u9fff\u300c\u300d\uff0c\u3002\uff1a\uff08\uff09\u3001\uff1b\uff01\uff1f]/;
  const SKIP = new Set(['SCRIPT', 'STYLE', 'TEXTAREA', 'CODE', 'PRE', 'NOSCRIPT']);
  // Attributes: skip only editors / explicit opt-out (still translate .markdown-body
  // aria-label and PRE chrome). Text nodes use tighter rules in translateText.
  const SKIP_ATTR_SEL = '[data-i18n-skip],.monaco-editor,.xterm,[contenteditable="true"]';
  // User-authored text only gets whole-string dictionary hits, never fragment
  // rewrites, so a sentence typed by a person is not turned into mixed prose.
  const DATA_SEL = '[data-i18n-data],.ai-user-bubble,.ai-think-body,.collab-process-body,.collab-list-item,.issue-title-cell b,#issueDetailTitle,.detail-desc,.comment-row p';
  const ATTRS = ['placeholder', 'title', 'alt', 'aria-label', 'aria-placeholder', 'aria-description', 'aria-roledescription', 'data-tip', 'data-tooltip', 'data-title'];
  const escape = s => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  // Short labels (外观, 保存) are applied only as whole-string matches.
  // Fragment replace of 1–2 character keys produced mixed Chinese/Vietnamese.
  // ≥3 Han, or any Han mixed with Latin (省 Token / 减少 Token / Worker日志).
  const fragments = Object.keys(dict).filter(k => {
    const han = (k.match(/[\u3400-\u9fff]/g) || []).length;
    if (han < 1) return false;
    if (han < 3 && !/[A-Za-z]/.test(k)) return false;
    const val = dict[k];
    return typeof val === 'string' && val.length && !HAN_CHARS.test(val);
  }).sort((a, b) => b.length - a.length);
  const fragmentREs = [];
  const CHUNK = 200;
  for (let i = 0; i < fragments.length; i += CHUNK) {
    const chunk = fragments.slice(i, i + CHUNK);
    fragmentREs.push(new RegExp('(?<![\\u3400-\\u9fff])(?:' + chunk.map(escape).join('|') + ')(?![\\u3400-\\u9fff])', 'g'));
  }
  function applyFragments(text) {
    const wordy = /[A-Za-zÀ-ỹ0-9]/;
    for (const re of fragmentREs) {
      text = text.replace(re, (m, offset, full) => {
        let rep = dict[m];
        if (typeof rep !== 'string') return m;
        const before = full[offset - 1] || '';
        const after = full[offset + m.length] || '';
        if (wordy.test(before) && wordy.test(rep[0] || '')) rep = ' ' + rep;
        if (wordy.test(rep[rep.length - 1] || '') && wordy.test(after)) rep = rep + ' ';
        return rep;
      });
    }
    return text;
  }
  // Whole-string %s templates so runtime text like 给规则起个名字 hits 给%s起个名字.
  const printfKeys = Object.keys(dict)
    .filter(k => {
      if (!k.includes('%s')) return false;
      const val = dict[k];
      if (typeof val !== 'string' || !val || HAN_CHARS.test(val)) return false;
      const lit = k.replace(/%s/g, '');
      const han = (lit.match(/[\u3400-\u9fff]/g) || []).length;
      if (han >= 2) return true;
      // Single-Han affix templates (`较%s`, `%s 项`, `%s值`) need whole-string printf
      // because fragment rules exclude keys with <3 Han and no Latin.
      if (han >= 1 && lit.trim().length >= 1) return true;
      return /[A-Za-z]{2,}/.test(lit) && lit.trim().length >= 3;
    })
    .sort((a, b) => b.length - a.length || a.split('%s').length - b.split('%s').length);
  const printfPatterns = printfKeys.map(k => {
    const parts = k.split('%s');
    let reSrc = '^';
    for (let i = 0; i < parts.length; i++) {
      reSrc += escape(parts[i]);
      if (i < parts.length - 1) reSrc += '([\\s\\S]+?)';
    }
    reSrc += '$';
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
      // Reject greedy short suffixes (e.g. %s运行) that swallow compound Chinese.
      // Slots may be numbers/Latin/exact dict keys only — never raw Han (even 1 char),
      // so 正在%s%s%s cannot carve 正在执行子 LOOP into 执/行/….
      // Exception: keys with enough fixed Han literals (≥3) are unique enough that
      // Han slots are safe (e.g. evolution title …（当前：%s）); fragments clean slots.
      const litHan = ((key.replace(/%s/g, '')).match(/[\u3400-\u9fff]/g) || []).length;
      const slots = m.slice(1);
      if (litHan < 3 && slots.some(slot => {
        const t = String(slot || '').trim();
        if (!t || !HAN_CHARS.test(t)) return false;
        if (Object.prototype.hasOwnProperty.call(dict, t) && dict[t] && !HAN_CHARS.test(dict[t])) return false;
        return (t.match(/[\u3400-\u9fff]/g) || []).length >= 1;
      })) continue;
      let i = 1;
      const filled = dict[key].replace(/%s/g, () => translateSlot(m[i++]));
      return text.replace(trimmed, filled);
    }
    return text;
  }
  const punct = [[/，/g, ', '], [/。/g, '. '], [/：/g, ': '], [/；/g, '; '], [/、/g, ', '], [/！/g, '! '], [/？/g, '? '], [/（/g, ' ('], [/）/g, ') '], [/「|」/g, '"'], [/『|』/g, '"']];
  const MONTHS_EN = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  const MONTHS_VI = ['Thg 1', 'Thg 2', 'Thg 3', 'Thg 4', 'Thg 5', 'Thg 6', 'Thg 7', 'Thg 8', 'Thg 9', 'Thg 10', 'Thg 11', 'Thg 12'];
  const MONTHS = lang === 'vi' ? MONTHS_VI : MONTHS_EN;
  // Digit+unit affixes (incl. short 1-Han units that dict fragments exclude).
  const UNITS = lang === 'vi'
    ? {
        次: ['lần', 'lần'], 步: ['bước', 'bước'], 个: ['', ''], 台: ['', ''], 条: ['', ''],
        项: ['mục', 'mục'], 轮: ['vòng', 'vòng'], 篇: ['bài', 'bài'], 类: ['loại', 'loại'],
        位: ['người', 'người'], 字: ['ký tự', 'ký tự'], 值: ['giá trị', 'giá trị'],
        亿: null, 万: null,
      }
    : {
        次: ['time', 'times'], 步: ['step', 'steps'], 个: ['', ''], 台: ['', ''], 条: ['', ''],
        项: ['item', 'items'], 轮: ['round', 'rounds'], 篇: ['article', 'articles'], 类: ['kind', 'kinds'],
        位: ['person', 'people'], 字: ['character', 'characters'], 值: ['value', 'values'],
        亿: null, 万: null,
      };
  const level = lang === 'vi' ? {高: 'Cao', 中: 'Trung bình', 低: 'Thấp'} : {高: 'High', 中: 'Medium', 低: 'Low'};
  const stage = lang === 'vi' ? 'Giai đoạn $1' : 'Stage $1';
  const round = lang === 'vi' ? 'Vòng $1' : 'Round $1';
  const inout = lang === 'vi' ? 'Vào $1 / Ra $2' : 'In $1 / Out $2';
  const stepOf = lang === 'vi' ? 'Bước $1/$2' : 'Step $1 of $2';
  const stepOnly = lang === 'vi' ? 'Bước $1' : 'Step $1';
  const patterns = [
    [/第\s*(\d+)\s*步[，,]\s*共\s*(\d+)\s*步/g, stepOf],
    [/第\s*(\d+)\s*步(?![\u3400-\u9fff])/g, stepOnly],
    [/第\s*(\d+)\s*(?:阶段|Stage)/g, stage],
    [/阶段\s*(\d+)(?:\s*\/\s*(\d+))?/g, (_, a, b) => (b ? (lang === 'vi' ? `Giai đoạn ${a}/${b}` : `Stage ${a}/${b}`) : (lang === 'vi' ? `Giai đoạn ${a}` : `Stage ${a}`))],
    [/第\s*(\d+)\s*(?:轮|Round)/g, round],
    [/ · (高|中|低) · /g, (_, p) => ` · ${level[p]} · `],
    [/入\s*(\d+)\s*\/\s*出\s*(\d+)/g, inout],
    [/(\d{4})年(\d{1,2})月/g, (_, y, m) => `${MONTHS[m - 1] || m} ${y}`],
    [/(^|[^\d])(\d{1,2})月(?![\u3400-\u9fff])/g, (_, pre, m) => pre + (MONTHS[m - 1] || m)],
    [/共\s*(\d+)/g, lang === 'vi' ? 'Tổng $1' : '$1'],
    [/更新于/g, lang === 'vi' ? 'cập nhật lúc' : 'updated'],
    [/近\s*(\d+)\s*天/g, lang === 'vi' ? 'Gần $1 ngày' : 'Last $1 days'],
    [/最近\s*(\d+)\s*天/g, lang === 'vi' ? '$1 ngày gần đây' : 'Last $1 days'],
    [/成功率/g, lang === 'vi' ? 'Tỷ lệ thành công' : 'Success rate'],
    [/累计/g, lang === 'vi' ? 'Tổng' : 'Total'],
    [/(\d+)\s*人(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 người' : '$1 people'],
    [/(\d+)\s*单(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 yêu cầu' : '$1 issues'],
    [/(^|[\s·])成功\s+(\d+)/g, lang === 'vi' ? '$1Thành công $2' : '$1Succeeded $2'],
    [/(^|[\s·])失败\s+(\d+)/g, lang === 'vi' ? '$1Thất bại $2' : '$1Failed $2'],
    [/于\s+(\d{1,2}:\d{2})/g, lang === 'vi' ? 'lúc $1' : 'at $1'],
    [/默认[:：]\s*/g, lang === 'vi' ? 'Mặc định: ' : 'Default: '],
    [/创建\s+/g, lang === 'vi' ? 'Tạo ' : 'Created '],
    [/LoopForge 云端/g, 'LoopForge Cloud'],
    [/云端/g, 'Cloud'],
    [/停下(?=[\u3400-\u9fffA-Za-zÀ-ỹ])/g, lang === 'vi' ? 'Dừng ' : 'Pause '],
    [/^停下$/g, lang === 'vi' ? 'Dừng' : 'Pause'],
    [/并归档/g, lang === 'vi' ? ' và lưu trữ' : ' and archive'],
    [/按\s*(?=SOP|PR|MR)/g, lang === 'vi' ? 'Theo ' : 'By '],
    [/(\d{4}-\d{2}-\d{2})\s*至\s*(\d{4}-\d{2}-\d{2})/g, '$1 – $2'],
    // Time units: keep 分钟/小时 ahead of bare 分; 刚刚 after · or alone.
    [/(\d+(?:\.\d+)?)\s*分钟前/g, lang === 'vi' ? '$1 phút trước' : '$1m ago'],
    [/(\d+(?:\.\d+)?)\s*小时前/g, lang === 'vi' ? '$1 giờ trước' : '$1h ago'],
    [/(\d+(?:\.\d+)?)\s*天前/g, lang === 'vi' ? '$1 ngày trước' : '$1d ago'],
    [/(\d+(?:\.\d+)?)\s*秒前/g, lang === 'vi' ? '$1 giây trước' : '$1s ago'],
    [/(\d+(?:\.\d+)?)\s*分钟(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 phút' : '$1 min'],
    [/(\d+(?:\.\d+)?)\s*小时(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 giờ' : '$1h'],
    [/(\d+(?:\.\d+)?)\s*秒(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 giây' : '$1s'],
    // N 分 M 秒 = duration; bare N 分 = score points in this UI.
    [/(\d+(?:\.\d+)?)\s*分\s+(\d+(?:\.\d+)?)\s*秒(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 phút $2 giây' : '$1m $2s'],
    [/(\d+(?:\.\d+)?)\s*分(?![\u3400-\u9fff钟])/g, lang === 'vi' ? '$1 điểm' : '$1 pts'],
    [/(^|[\s·（(])刚刚(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1Vừa xong' : '$1just now'],
    [/(^|[\s·])尚未(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1Chưa' : '$1Not yet'],
    [/（等待\s*([^）]+)）/g, lang === 'vi' ? '(chờ $1)' : '(waiting $1)'],
    [/\(等待\s*([^)]+)\)/g, lang === 'vi' ? '(chờ $1)' : '(waiting $1)'],
    [/等待(?=\s*[\d])/g, lang === 'vi' ? 'chờ' : 'waiting'],
    // Timing chip: 执行/端到端 are 2-char labels before durations (not fragment-eligible alone).
    [/执行(?=\s*[\d.])/g, lang === 'vi' ? 'Chạy' : 'Run'],
    [/端到端(?=\s*[\d.])/g, lang === 'vi' ? 'Đầu cuối' : 'End-to-end'],
    [/已占\s*(\d+)\s*\/\s*(\d+)/g, lang === 'vi' ? 'Đã dùng $1 / $2' : 'Used $1 / $2'],
    [/(^|[\s·])不限(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1Không giới hạn' : '$1Unlimited'],
    [/并行\s*(\d+)/g, lang === 'vi' ? 'song song $1' : 'parallel $1'],
    [/^[？?]+/, ''],
    // Scale units used in skillhub download counts (亿/万 → M/K style).
    [/(\d+(?:\.\d+)?)\s*亿(?![\u3400-\u9fff])/g, (_, n) => {
      const v = Number(n) * 100;
      return lang === 'vi' ? `${v} triệu` : `${v}M`;
    }],
    [/(\d+(?:\.\d+)?)\s*万(?![\u3400-\u9fff])/g, (_, n) => {
      const v = Number(n) * 10;
      const rounded = Number.isInteger(v) ? String(v) : v.toFixed(1).replace(/\.0$/, '');
      return lang === 'vi' ? `${rounded} nghìn` : `${rounded}K`;
    }],
    // Prefix fragments that are <3 Han alone (较/本/该) before a Latin/digit hole.
    [/较(?=[\wÀ-ỹ(])/g, lang === 'vi' ? 'So với ' : 'vs. '],
    [/本(?=[\wÀ-ỹ])/g, lang === 'vi' ? '' : 'This '],
    [/该(?=[\wÀ-ỹ])/g, lang === 'vi' ? '' : 'This '],
    [/该(月|周|日)(?=[\s\d])/g, (_, g) => {
      const map = lang === 'vi'
        ? {月: 'tháng này', 周: 'tuần này', 日: 'hôm nay'}
        : {月: 'this month', 周: 'this week', 日: 'today'};
      return map[g] || g;
    }],
    // Suffix 值 after Latin/digit labels (API_KEY值); 等 after a value.
    [/([A-Za-z0-9_)\]])值(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1 giá trị' : '$1 value'],
    [/([A-Za-z0-9_%]|」|》|\)|\]|})等(?![\u3400-\u9fff])/g, lang === 'vi' ? '$1…' : '$1…'],
    [/(\d+(?:\.\d+)?)\s*(次|步|个|台|条|项|轮|篇|类|位|字|值)(?![\u3400-\u9fff])/g, (_, n, u) => {
      const pair = UNITS[u];
      if (!pair) return n;
      const word = pair[Number(n) === 1 ? 0 : 1];
      return word ? `${n} ${word}` : n;
    }],
  ];
  const cache = new Map();

  function translateExact(text) {
    const trimmed = text && text.trim();
    return trimmed && Object.prototype.hasOwnProperty.call(dict, trimmed) && dict[trimmed] && !HAN_CHARS.test(dict[trimmed])
      ? text.replace(trimmed, dict[trimmed]) : text;
  }

  function translate(text) {
    if (!text || !HAN.test(text)) return text;
    const hit = cache.get(text);
    if (hit !== undefined) return hit;
    // Drop leading fullwidth/ASCII ? so confirm/impact fragments still hit printf keys.
    const cleaned = text.replace(/^[？?]+/, '');
    const trimmed = cleaned.trim();
    let out;
    // Exact key and printf templates first (original CJK punctuation), then
    // fragments/patterns. Punctuation normalization is fallback only.
    if (Object.prototype.hasOwnProperty.call(dict, trimmed) && dict[trimmed] && !HAN_CHARS.test(dict[trimmed])) {
      out = cleaned.replace(trimmed, dict[trimmed]);
    } else {
      out = applyPrintf(cleaned);
    }
    if (HAN.test(out)) {
      out = applyFragments(out);
      for (const [re, rep] of patterns) out = out.replace(re, rep);
    }
    // Normalize leftover CJK punctuation only after dict/printf/fragments — never
    // before lookup (PR #8 regression: 、（： rewritten before …（当前：%s） matched).
    if (out !== text && /[\u3001\uff0c\u3002\uff1a\uff1b\uff01\uff1f\uff08\uff09\u300c\u300d\u300e\u300f]/.test(out)) {
      for (const [re, rep] of punct) out = out.replace(re, rep);
      out = out.replace(/:\s*:/g, ':').replace(/ {2,}/g, ' ').replace(/ ([,.:;!?)])/g, '$1').replace(/\( /g, '(');
      if (/^\s/.test(text) === false) out = out.replace(/^\s+/, '');
      if (/\s$/.test(text) === false) out = out.replace(/\s+$/, '');
    } else if (out !== text) {
      out = out.replace(/ {2,}/g, ' ');
      if (/^\s/.test(text) === false) out = out.replace(/^\s+/, '');
      if (/\s$/.test(text) === false) out = out.replace(/\s+$/, '');
    }
    if (cache.size > 20000) cache.clear();
    cache.set(text, out);
    return out;
  }
  window.lfTranslate = translate;

  function skippedHard(el) {
    return !el || (SKIP.has(el.tagName) && el.tagName !== 'PRE' && el.tagName !== 'CODE' && el.tagName !== 'TEXTAREA');
  }
  // closest() stops at the shadow boundary; climb through hosts so skip rules
  // still apply when UI chrome lives inside an open shadow root.
  function closestAcrossShadow(el, selector) {
    let node = el;
    while (node) {
      if (node.nodeType === 1 && node.matches && node.matches(selector)) return node;
      if (node.nodeType === 1 && node.closest) {
        const hit = node.closest(selector);
        if (hit) return hit;
      }
      const root = node.getRootNode && node.getRootNode();
      if (root && root.nodeType === 11 && root.host) {
        node = root.host;
        continue;
      }
      break;
    }
    return null;
  }
  function inPreOrCode(el) {
    if (!el) return false;
    if (el.tagName === 'PRE' || el.tagName === 'CODE') return true;
    return !!closestAcrossShadow(el, 'pre, code');
  }
  function translateText(node) {
    const parent = node.parentElement;
    if (!parent) return;
    // Editors / logs / contenteditable: leave text alone.
    if (closestAcrossShadow(parent, '[data-i18n-skip],.monaco-editor,.xterm,.log-line,.run-log,[contenteditable="true"]')) return;
    // PRE/CODE and markdown-body: whole-string hits only (UI chrome like 生成中… /
    // revision hint / hidden preview aria is handled via attrs). Avoid fragment
    // rewrites inside code or user markdown.
    if (inPreOrCode(parent) || closestAcrossShadow(parent, '.markdown-body')) {
      const next = translateExact(node.nodeValue);
      if (next !== node.nodeValue) node.nodeValue = next;
      return;
    }
    if (skippedHard(parent)) return;
    const next = closestAcrossShadow(parent, DATA_SEL) ? translateExact(node.nodeValue) : translate(node.nodeValue);
    if (next !== node.nodeValue) node.nodeValue = next;
  }
  function translateAttrs(el) {
    if (!el || closestAcrossShadow(el, SKIP_ATTR_SEL)) return;
    for (const name of ATTRS) {
      const value = el.getAttribute && el.getAttribute(name);
      if (value && HAN.test(value)) {
        const next = closestAcrossShadow(el, DATA_SEL) ? translateExact(value) : translate(value);
        if (next !== value) el.setAttribute(name, next);
      }
    }
    if (el.tagName === 'INPUT' && /^(button|submit|reset)$/i.test(el.type) && HAN.test(el.value)) el.value = translate(el.value);
  }
  // CSS overlays in chat-codex.css read content:attr(data-title). Stamp Chinese
  // source titles so ATTRS / translateAttrs can localize them (hosts may be
  // legacy or injected without setting data-title themselves).
  function stampCssOverlayTitle(el) {
    if (!el || el.nodeType !== 1 || !el.classList) return;
    if (el.classList.contains('collab-image-thumb') && !el.getAttribute('data-title')) {
      el.setAttribute('data-title', '图片无法加载');
    }
    if (el.classList.contains('ai-compose-box') && !el.getAttribute('data-title')) {
      el.setAttribute('data-title', '松开即可上传图片或文件');
    }
  }
  function stampCssOverlayTitles(root) {
    if (!root) return;
    stampCssOverlayTitle(root);
    if (!root.querySelectorAll) return;
    root.querySelectorAll('.collab-image-thumb:not([data-title]), .ai-compose-box:not([data-title])').forEach(stampCssOverlayTitle);
  }
  function walk(node) {
    if (!node) return;
    if (node.nodeType === 3) return translateText(node);
    // ShadowRoot / DocumentFragment (nodeType 11): TreeWalker needs an Element
    // root, so walk each child. lfI18nObserve relies on this for closed roots
    // and already-populated open roots.
    if (node.nodeType === 11) {
      stampCssOverlayTitles(node);
      for (const child of Array.from(node.childNodes || [])) walk(child);
      return;
    }
    if (node.nodeType !== 1) return;
    stampCssOverlayTitles(node);
    translateAttrs(node);
    if (closestAcrossShadow(node, '[data-i18n-skip],.monaco-editor,.xterm,.log-line,.run-log,[contenteditable="true"]')) return;
    if (SKIP.has(node.tagName) && node.tagName !== 'PRE' && node.tagName !== 'CODE') return;
    // Open shadow roots are invisible to TreeWalker; walk them explicitly.
    if (node.shadowRoot) walkShadowRoot(node.shadowRoot);
    const tw = doc.createTreeWalker(node, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT, {
      acceptNode: n => {
        if (n.nodeType !== 1) return NodeFilter.FILTER_ACCEPT;
        if (closestAcrossShadow(n, '[data-i18n-skip],.monaco-editor,.xterm,.log-line,.run-log,[contenteditable="true"]')) {
          return NodeFilter.FILTER_REJECT;
        }
        if (SKIP.has(n.tagName) && n.tagName !== 'PRE' && n.tagName !== 'CODE') {
          if (n.tagName === 'TEXTAREA') translateAttrs(n);
          return NodeFilter.FILTER_REJECT;
        }
        if (n.shadowRoot) walkShadowRoot(n.shadowRoot);
        translateAttrs(n);
        return NodeFilter.FILTER_ACCEPT;
      },
    });
    let n;
    while ((n = tw.nextNode())) {
      if (n.nodeType === 3) translateText(n);
      else translateAttrs(n);
    }
  }
  const OBSERVE_OPTS = {subtree: true, childList: true, characterData: true, attributes: true, attributeFilter: ATTRS};
  const observedRoots = new WeakSet();
  function walkShadowRoot(root) {
    if (!root || observedRoots.has(root)) {
      if (root) walk(root);
      return;
    }
    observedRoots.add(root);
    walk(root);
    observer.observe(root, OBSERVE_OPTS);
  }
  /** Explicit opt-in for hosts that attach closed roots or mount late. */
  window.lfI18nObserve = root => {
    if (!root) return;
    if (root.nodeType === 11) walkShadowRoot(root);
    else walk(root);
  };
  function translateTitle() {
    const next = translate(doc.title);
    if (next !== doc.title) doc.title = next;
  }

  const observer = new MutationObserver(records => {
    for (const r of records) {
      if (r.type === 'childList') {
        r.addedNodes.forEach(node => {
          walk(node);
          if (node.nodeType === 1) {
            if (node.tagName === 'IFRAME') bindFrame(node);
            else if (node.querySelectorAll) node.querySelectorAll('iframe').forEach(bindFrame);
          }
        });
      } else if (r.type === 'characterData') translateText(r.target);
      else if (r.type === 'attributes') translateAttrs(r.target);
    }
  });
  function bindFrame(iframe) {
    if (!iframe || iframe.tagName !== 'IFRAME' || iframe.dataset.lfI18nBound === '1') return;
    const run = () => {
      try {
        const doc = iframe.contentDocument;
        if (!doc || !doc.defaultView) return;
        // Chatbot and other same-origin frames that already load /i18n.js
        // keep their own observer. Still walk once in case their boot lagged.
        if (doc.body) walk(doc.body);
        if (doc.title && HAN.test(doc.title)) doc.title = translate(doc.title);
        if (!doc.defaultView.lfTranslate && doc.body) {
          observer.observe(doc.body, OBSERVE_OPTS);
        }
        iframe.dataset.lfI18nBound = '1';
      } catch (_) { /* cross-origin preview frames stay untouched */ }
    };
    iframe.addEventListener('load', run);
    try {
      const doc = iframe.contentDocument;
      if (doc && (doc.readyState === 'complete' || doc.body)) run();
    } catch (_) { /* ignore */ }
  }
  function collectShadowRoots(root, out = []) {
    if (!root || !root.querySelectorAll) return out;
    const nodes = root.querySelectorAll ? root.querySelectorAll('*') : [];
    for (const el of nodes) {
      if (el.shadowRoot) {
        out.push(el.shadowRoot);
        collectShadowRoots(el.shadowRoot, out);
      }
    }
    return out;
  }
  // Install before any component mounts (i18n.js loads first via boot).
  // Only open roots are reachable; closed roots need lfI18nObserve.
  const nativeAttachShadow = Element.prototype.attachShadow;
  Element.prototype.attachShadow = function attachShadowPatched(init) {
    const shadow = nativeAttachShadow.call(this, init);
    if (init && init.mode === 'open') {
      try { walkShadowRoot(shadow); } catch (_) { /* observer may not exist yet during early boot */ }
    }
    return shadow;
  };
  function start() {
    walk(doc.body);
    for (const root of collectShadowRoots(doc)) walkShadowRoot(root);
    translateTitle();
    observer.observe(doc.body, OBSERVE_OPTS);
    doc.querySelectorAll('iframe').forEach(bindFrame);
    const title = doc.querySelector('title');
    if (title) new MutationObserver(translateTitle).observe(title, {childList: true, characterData: true, subtree: true});
  }
  if (doc.body) start();
  else doc.addEventListener('DOMContentLoaded', start, {once: true});

  const nativeConfirm = window.confirm.bind(window);
  const nativeAlert = window.alert.bind(window);
  const nativePrompt = window.prompt.bind(window);
  window.confirm = message => nativeConfirm(translate(String(message ?? '')));
  window.alert = message => nativeAlert(translate(String(message ?? '')));
  window.prompt = (message, value) => nativePrompt(translate(String(message ?? '')), value);
})();
