(() => {
  const content = document.getElementById('content');
  const t = window.lfT || ((zh) => zh);
  document.title = t('确认 Bot 操作 · LoopForge');
  const escape = s => String(s || '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  // The draft ID travels in the fragment; chat clients may append punctuation.
  const pick = v => (String(v || '').toLowerCase().match(/[a-f0-9]{32}/) || [''])[0];
  const linked = pick(new URLSearchParams(location.hash.slice(1)).get('draft'));
  const id = linked || sessionStorage.getItem('botApproveDraft') || '';
  if (linked) { sessionStorage.setItem('botApproveDraft', linked); history.replaceState(null, '', location.pathname); }

  async function request(path, method, body) {
    const response = await fetch(path, {
      method: method || 'GET',
      headers: method ? {'Content-Type': 'application/json'} : {},
      body: method ? JSON.stringify(body || {}) : undefined,
      credentials: 'same-origin',
      cache: 'no-store',
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok && !data.draft) throw new Error(t(data.error || '请求未完成'));
    return response.ok ? data : Object.assign(data.draft, {notice: data.error});
  }

  function failure(error) {
    // Translate first, then inject — keeps Chinese keys out of HTML templates
    // so coverage does not treat `${escape(t('…'))}` as a display string.
    const hint = t('请回到聊天中重新发起请求。');
    content.innerHTML = `<p class="error">${escape(error.message)}</p><p>${escape(hint)}</p>`;
  }

  const labels = {
    pending: t('等待确认'),
    executing: t('执行中'),
    executed: t('已执行'),
    failed: t('部分或全部未完成'),
    needs_review: t('执行中断，待核对'),
    expired: t('已过期'),
    cancelled: t('已取消'),
  };

  function meta(d) {
    const rows = [
      [t('机器人'), d.botName],
      [t('项目'), d.projectName],
      [t('状态'), labels[d.status] || d.status],
      [t('有效期至'), d.status === 'pending' ? new Date(d.expiresAt).toLocaleString() : ''],
    ].filter(([, v]) => v);
    return `<dl>${rows.map(([k, v]) => `<dt>${escape(k)}</dt><dd>${escape(v)}</dd>`).join('')}</dl>`;
  }

  function render(d) {
    const ops = `<ol>${(d.operations || []).map(o => `<li>${escape(String(o).replace(/^\d+\.\s*/, ''))}</li>`).join('')}</ol>`;
    // Classify API result lines on the original Chinese prefixes; translate for display only.
    const resultTitle = t('执行结果');
    const results = d.results?.length
      ? `<p>${escape(resultTitle)}</p><ol>${d.results.map(r => {
          const raw = String(r);
          const ok = /^已(完成|启动)/.test(raw);
          return `<li class="${ok ? 'ok' : 'error'}">${escape(t(raw))}</li>`;
        }).join('')}</ol>`
      : '';
    const notice = d.notice
      ? `<p class="error">${escape(t(d.notice))}</p>`
      : d.reason
        ? `<p class="${d.status === 'needs_review' ? 'error' : ''}">${escape(t(d.reason))}</p>`
        : '';

    if (d.status === 'pending') {
      // New requirements: pick the LOOP and whether to start it right away.
      // The first option is the project default (empty value), like the
      // requirement form on the platform.
      const options = i => {
        // Pass Chinese into lfT so printf key 项目默认 LOOP（%s） matches; slots translate too.
        const defLabel = t(`项目默认 LOOP（${i.defaultWorkflowName || '按来源默认'}）`);
        return `<option value="" ${i.workflowId ? '' : 'selected'}>${escape(defLabel)}</option>`
          + (d.workflows || []).map(w => `<option value="${escape(w.id)}" ${w.id === i.workflowId ? 'selected' : ''}>${escape(w.name)}</option>`).join('');
      };
      // The repository: the project default first (empty value), then the
      // project's repositories. Shown when the project has any.
      const repos = d.repositories || [];
      const repoOptions = i => {
        const defLabel = i.defaultRepositoryName
          ? t(`项目默认仓库（${i.defaultRepositoryName}）`)
          : t('不绑定仓库（项目未设默认仓库）');
        return `<option value="" ${i.repositoryId ? '' : 'selected'}>${escape(defLabel)}</option>`
          + repos.map(r => `<option value="${escape(r.id)}" ${r.id === i.repositoryId ? 'selected' : ''}>${escape(r.name)}</option>`).join('');
      };
      const repoLabel = t('仓库');
      const repoField = i => repos.length
        ? `<label>${escape(repoLabel)}<br><select class="repo">${repoOptions(i)}</select></label>`
        : '';
      const sopHeading = t(repos.length ? '新需求使用的仓库和 LOOP' : '新需求使用的LOOP');
      const startLabel = t('创建后立即启动这个 LOOP');
      const sops = (d.newIssues || []).length
        ? `<p>${escape(sopHeading)}</p>${d.newIssues.map(i =>
            `<div class="sop" data-index="${i.index}"><strong>${escape(i.title)}</strong>${repoField(i)}`
            + `<label>LOOP<br><select class="wf">${options(i)}</select></label>`
            + `<label><input type="checkbox"> ${escape(startLabel)}</label></div>`
          ).join('')}`
        : '';
      const intro = t('Bot 将使用你的平台账号和项目权限执行以下操作：');
      const confirmLabel = t('确认执行');
      const cancelLabel = t('取消');
      const onceNote = t('每个确认链接只能执行一次；重复点击不会重复执行。');
      content.innerHTML = `${meta(d)}<p>${escape(intro)}</p>${ops}${sops}${notice}`
        + `<p><button id="confirm">${escape(confirmLabel)}</button> <button class="secondary" id="cancel">${escape(cancelLabel)}</button></p>`
        + `<small>${escape(onceNote)}</small>`;
      const choice = el => {
        const c = {
          index: Number(el.dataset.index),
          workflowId: el.querySelector('select.wf').value,
          start: el.querySelector('input[type=checkbox]').checked,
        };
        const repo = el.querySelector('select.repo');
        if (repo) c.repositoryId = repo.value;
        return c;
      };
      document.getElementById('confirm').onclick = () => act('confirm', {choices: [...content.querySelectorAll('.sop')].map(choice)});
      document.getElementById('cancel').onclick = () => act('cancel');
      return;
    }
    const refreshNote = d.status === 'executing' ? t('正在执行，页面会自动刷新…') : '';
    const back = t('返回平台');
    content.innerHTML = `${meta(d)}${ops}${notice}${results}${refreshNote ? `<small>${escape(refreshNote)}</small>` : ''}<p><a class="button" href="/#/dashboard">${escape(back)}</a></p>`;
    if (d.status === 'executing') setTimeout(() => load().catch(failure), 2500);
  }

  async function act(kind, body) {
    content.querySelectorAll('button').forEach(b => b.disabled = true);
    try { render(await request(`/api/bot-drafts/${id}/${kind}`, 'POST', body)); }
    catch (error) { failure(error); }
  }

  async function load() { render(await request(`/api/bot-drafts/${id}`)); }

  async function start() {
    if (!/^[a-f0-9]{32}$/.test(id)) throw new Error(t('确认链接无效'));
    const auth = await request('/api/auth/current?return_url=' + encodeURIComponent(location.origin + location.pathname));
    if (!auth.user || auth.user.isGuest) {
      const loginHint = t('请登录与聊天账号绑定的平台账号后确认。');
      const loginLabel = t('登录平台');
      content.innerHTML = `<p>${escape(loginHint)}</p><button id="login">${escape(loginLabel)}</button>`;
      document.getElementById('login').onclick = () => {
        if (auth.loginUrl) location.href = auth.loginUrl;
        else failure(new Error(t('登录入口不可用')));
      };
      return;
    }
    await load();
  }

  start().catch(failure);
})();
