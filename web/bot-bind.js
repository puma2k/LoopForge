(() => {
  const content = document.getElementById('content');
  const t = window.lfT || ((zh) => zh);
  document.title = t('关联聊天账号 · LoopForge');
  const escape = s => String(s || '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  // Plain-text chats (Feishu, DingTalk) auto-link URLs loosely and may append
  // trailing punctuation or percent-escapes, so take the 64-hex token from the
  // fragment or query wherever it appears instead of requiring an exact value.
  const pick = v => (String(v || '').toLowerCase().match(/[a-f0-9]{64}/) || [''])[0];
  const linked = pick(new URLSearchParams(location.hash.slice(1)).get('request')) || pick(new URLSearchParams(location.search).get('request'));
  let token = linked || sessionStorage.getItem('wecomBindingToken') || '';
  if (location.hash || location.search) { history.replaceState(null, '', location.pathname); }
  if (linked) { sessionStorage.setItem('wecomBindingToken', linked); }

  const isDiscord = data => (data && (data.channel === 'discord' || data.channelKind === 'discord'));

  async function request(path, body) {
    const response = await fetch(path, {
      method: body ? 'POST' : 'GET',
      headers: body ? {'Content-Type': 'application/json'} : {},
      body: body ? JSON.stringify(body) : undefined,
      credentials: 'same-origin',
      cache: 'no-store',
    });
    const data = await response.json();
    if (!response.ok) throw new Error(t(data.error || '请求未完成'));
    return data;
  }

  function failure(error, channel) {
    // Discord only has /link; unknown channel must not push WeCom/飞书 “绑定账号”.
    const hint = channel === 'discord'
      ? t('请回到 Discord，运行 /link 获取新链接。')
      : channel
        ? t('请回到聊天中，向机器人发送“绑定账号”获取新链接。')
        : t('请回到聊天中获取新的绑定链接。');
    content.innerHTML = `<p class="error">${escape(error.message)}</p><p>${escape(hint)}</p>`;
  }

  // Shows what is being bound: channel, Bot, project and the masked sender.
  function summary(data) {
    const rows = [
      [t('渠道'), data.channelName],
      [t('机器人'), data.botName],
      [t('项目'), data.projectName],
      [t('发送者'), data.sender],
    ].filter(([, v]) => v);
    return rows.length
      ? `<dl id="binding-meta">${rows.map(([k, v]) => `<dt>${escape(k)}</dt><dd>${escape(v)}</dd>`).join('')}</dl>`
      : '';
  }

  function claimedPanel(result) {
    const login = escape(result.loginName);
    if (isDiscord(result)) {
      const code = result.confirmCode || String(result.command || '').replace(/^\/bind\s+/, '');
      return `<p>${escape(t('最后一步：在 Discord 用 /link 确认'))}</p>`
        + `<p>${escape(t('复制下面的确认码，回到 Discord 运行 /link，并将确认码填入 code 选项。'))}</p>`
        + `<code id="command">${escape(code)}</code>`
        + `<p><button id="copy">${escape(t('复制确认码'))}</button></p>`
        + `<p>${escape(t('将关联到'))} <strong>${login}</strong>。${escape(t('请勿转发确认码。'))}</p>`
        + `<small>${escape(t('等待聊天中的确认，页面会自动更新…'))}</small>`;
    }
    return `<p>${escape(t('最后一步：由原聊天发送者确认'))}</p>`
      + `<p>${escape(t('复制下面的指令，发回提供绑定链接的 Bot。群聊请 @Bot，也可以在同一 Bot 的单聊里发送。'))}</p>`
      + `<code id="command">${escape(result.command)}</code>`
      + `<p><button id="copy">${escape(t('复制确认指令'))}</button></p>`
      + `<p>${escape(t('将关联到'))} <strong>${login}</strong>。${escape(t('请勿转发确认码。'))}</p>`
      + `<small>${escape(t('等待聊天中的确认，页面会自动更新…'))}</small>`;
  }

  function wireCopy(result) {
    const button = document.getElementById('copy');
    const payload = isDiscord(result)
      ? (result.confirmCode || String(result.command || '').replace(/^\/bind\s+/, ''))
      : result.command;
    button.onclick = () => navigator.clipboard.writeText(payload).then(() => {
      button.textContent = t('已复制');
    }).catch(() => {
      button.textContent = t('请选中上方指令复制');
    });
  }

  async function start() {
    if (!/^[a-f0-9]{64}$/.test(token)) throw new Error(t('绑定链接无效'));
    const auth = await request('/api/auth/current?return_url=' + encodeURIComponent(location.origin + location.pathname));
    if (!auth.user || auth.user.isGuest) {
      content.innerHTML = `<p>${escape(t('请登录你自己的平台账号。登录后仍需由原聊天发送者确认，绑定才会生效。'))}</p>`
        + `<button id="login">${escape(t('登录平台'))}</button>`
        + `<button class="secondary" id="local" hidden>${escape(t('本地验收登录'))}</button>`;
      document.getElementById('login').onclick = () => {
        if (auth.loginUrl) location.href = auth.loginUrl;
        else failure(new Error(t('登录入口不可用')));
      };
      const local = await request('/api/auth/local').catch(() => ({enabled: false}));
      if (local.enabled) {
        const button = document.getElementById('local');
        button.hidden = false;
        button.onclick = () => request('/api/auth/local', {}).then(start).catch(err => failure(err));
      }
      return;
    }
    const data = await request('/api/bot-bindings/status', {token});
    if (data.status === 'confirmed') { complete(data.loginName); return; }
    content.innerHTML = `${summary(data)}`
      + `<p>${escape(t('当前平台账号'))}</p>`
      + `<p id="account">${escape(auth.user.chineseName)} · ${escape(data.loginName)}</p>`
      + `<p>${escape(t('绑定后，Bot 会使用此账号的个人凭据和项目权限执行你的指令。请确认这是你本人使用的账号。'))}</p>`
      + `<button id="claim">${escape(t('确认平台账号'))}</button>`
      + `<p><small>${escape(t('群里的其他人点击链接不会直接完成绑定。'))}</small></p>`;
    document.getElementById('claim').onclick = async () => {
      const button = document.getElementById('claim');
      button.disabled = true;
      try {
        const result = await request('/api/bot-bindings/claim', {token});
        if (result.status === 'confirmed') { complete(result.loginName); return; }
        content.innerHTML = claimedPanel(result);
        wireCopy(result);
        poll(result.loginName, result.channel || result.channelKind);
      } catch (error) {
        failure(error, data.channel || data.channelKind);
      }
    };
  }

  function complete(login) {
    sessionStorage.removeItem('wecomBindingToken');
    content.innerHTML = `<h2>${escape(t('已完成关联'))}</h2>`
      + `<p>${escape(t('当前聊天账号已关联到'))} <strong>${escape(login)}</strong>。</p>`
      + `<p>${escape(t('请回到 Bot 重新发送刚才的请求。可在平台个人配置中解除绑定。'))}</p>`
      + `<a class="button" href="/#/settings">${escape(t('查看个人配置'))}</a>`;
  }

  function poll(login, channel) {
    const timer = setInterval(async () => {
      try {
        const data = await request('/api/bot-bindings/status', {token});
        if (data.status === 'confirmed') {
          clearInterval(timer);
          complete(login);
        }
      } catch (error) {
        clearInterval(timer);
        failure(error, channel);
      }
    }, 2500);
  }

  start().catch(err => failure(err));
})();
