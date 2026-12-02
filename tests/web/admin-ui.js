// 本地文件即可运行；不启动服务器、不替换生产函数，也不访问 Google。
window.addEventListener('error', event => {
  document.documentElement.dataset.testStatus = 'failed';
  document.documentElement.dataset.testError = event.message;
});

function assertUI(condition, message) {
  if (!condition) throw new Error(message);
}

(async () => {
try {
  const failed = renderAccountQuota({ ok: false, error: '<img src=x onerror=alert(1)>请重试' }).outerHTML;
  assertUI(failed.includes('&lt;img') && !failed.includes('<img'), '额度错误必须转义');
  assertUI(!failed.includes('剩余 0%'), '查询失败不能显示为额度耗尽');
  const partial = renderAccountQuota({ ok: true, fetched_at: 1792080000,
    five_hour: { remain_percent: 37, reset_at: 1792093504 } }).outerHTML;
  assertUI(partial.includes('37%') && partial.includes('未提供'), '缺失档位不能伪造');
  assertUI(renderQuotaMetric('5 小时', { remain_percent: 0, reset_at: 1792093504 }).outerHTML.includes('fail'), '耗尽需要文本与状态提示');
  assertUI(renderQuotaMetric('每周', { remain_percent: 13, reset_at: 1792093504 }).outerHTML.includes('warn'), '低额度应突出显示');
  const fields = RT_GROUPS.flatMap(group => group.fields);
  assertUI(fields.find(field => field.k === 'max_prompt_bytes').hint.includes('附件'), '字节上限提示必须说明附件路径');
  assertUI(ERR_DESC.model_downgraded?.includes('模型'), '模型校验失败应有对应统计说明');
  assertUI(new Set(fields.map(field => field.k)).size === fields.length, '设置字段不能重复');
  const form = renderRuntimeConfig({ strict_model: true, strict_model_cooldown_min: 300, video_poll_attempts: 45, video_poll_interval_sec: 8, quota_aware_pick: true, quota_poll_interval_sec: 60, request_timeout_sec: 45 }, ['gemini-3.6-flash']);
  document.getElementById('app').innerHTML = form;
  assertUI(document.getElementById('rt_strict_model')?.checked, '严格模型开关应显示保存值');
  assertUI(document.getElementById('rt_quota_aware_pick')?.checked, '额度选号开关应显示保存值');
  assertUI(document.getElementById('rt_quota_poll_interval_sec')?.value === '60', '轮询间隔应显示保存值');
  assertUI(document.getElementById('rt_request_timeout_sec')?.value === '45', '上游超时应显示保存值');
  assertUI(!partial.includes('缓存') && !partial.includes('更新于'), '正常额度仅展示指标');
  const stale = renderAccountQuota({ ok: true, cached: true, fetched_at: 1792080000,
    five_hour: { remain_percent: 37 } }, '连接超时');
  assertUI(stale.querySelector('.quota-stale')?.textContent.includes('缓存'), '刷新失败时标识缓存');
  assertUI(stale.textContent.includes('37%'), '刷新失败时保留成功数据');
  assertUI(!renderAccountQuota({ ok: true, cached: true }).querySelector('.quota-stale'), '服务端缓存命中属于正常响应');
  assertUI(ERR_DESC.bad_tool_output?.includes('位置'), '坏工具输出应有独立诊断');
  assertUI(parseCookieStr('SAPISID=a=b; SID=x').SAPISID === 'a=b', '拆分后 Cookie 解析应保留等号');
  const exported = [{name: 'SAPISID', value: 'parent', domain: '.google.com'},
    {name: 'SAPISID', value: 'selected', domain: 'gemini.google.com'},
    {name: 'EXTRA', value: 'skip', domain: 'gemini.google.com.example.test'},
    {name: 'OSID', value: 'included', domain: '.google.com'}];
  assertUI(parsePastedCookie(JSON.stringify(exported)) === 'SAPISID=selected; OSID=included', 'JSON 导入应优先使用更具体的域并排除其他域');
  assertUI(parsePastedCookie(JSON.stringify({cookies: exported, origins: []})).includes('OSID=included'), '识别 storageState');
  assertUI(parsePastedCookie('{"SAPISID":"quoted=","SID":"test"}') === 'SAPISID=quoted=; SID=test', '识别 JSON 键值对象');
  assertUI(parsePastedCookie('{"cookie":"Cookie: SAPISID=k"}') === 'SAPISID=k', '识别旧 Cookie JSON 包装');
  try {
    parsePastedCookie('[{');
    throw new Error('不完整 JSON 被接受');
  } catch (error) {
    assertUI(error.message.includes('格式有误'), '不完整 JSON 应有明确提示');
  }
  assertUI(parsePastedCookie('curl.exe ^"https://gemini.google.com^" ^\r\n -H ^"Cookie: SAPISID=a=b; OSID=x^"') === 'SAPISID=a=b; OSID=x', '解析 Windows cURL 的 Cookie 请求头');
  assertUI(parsePastedCookie('curl https://gemini.google.com -b \'SAPISID=x^y; OSID=z\'') === 'SAPISID=x^y; OSID=z', 'POSIX cURL 保留 Cookie 中的脱字符');

  const messageHost = document.createElement('div');
  showPageMessage(messageHost, '<img src=x onerror=alert(1)>连接超时', 'alert');
  assertUI(messageHost.textContent.includes('<img') && messageHost.querySelectorAll('img').length === 0, '页面错误按文本展示');
  assertUI(messageHost.firstElementChild.getAttribute('role') === 'alert', '页面错误应带提示角色');
  messageHost.replaceChildren(renderSideStats({ version: '<svg onload=alert(1)>', models: [] }, { items: [] }, { items: [] }));
  assertUI(messageHost.querySelectorAll('svg').length === 0 && messageHost.textContent.includes('<svg'), '版本信息按文本展示');
  assertUI(messageHost.querySelectorAll('.sf-row').length === 4, '侧栏应展示四项状态');

  mountPageMarkup(document.getElementById('app'), renderShellMarkup(mobileNavViewport.matches));
  syncMobileNavigation();
  assertUI(document.querySelector('.brand-text').textContent.includes('GemRelay'), '管理面板应显示 GemRelay 品牌');
  document.getElementById('pageTitle').textContent = 'Cookie 池';
  const items = [
    { id: 1, label: '主账号', status: 'enabled', health: 'ok', has_1psidts: true },
    { id: 2, label: '备用账号', status: 'disabled', health: 'disabled', has_1psidts: true },
    { id: 3, label: '等待重新登录', status: 'enabled', health: 'dead', fail_count: 1 },
    { id: 4, label: '<script>不可执行</script>', status: 'enabled', health: 'unknown' },
  ].map(item => ({ cookie_count: 9, key_total: 10, key_cookies: ['SAPISID', 'SID'], has_osid: false, authuser: item.id === 1 ? 1 : 0, ...item }));
  document.getElementById('main').innerHTML = renderCookiePool({ items, total: 4, enabled: 3, quota_poll_interval_sec: 60 });
  labelTableCells(document.getElementById('main'));
  assertUI(document.getElementById('main').textContent.includes('/u/1'), '账号列表应展示实际 Google 账号序号');
  const importTask = addCookieAcct();
  let dialog = document.querySelector('.modal-overlay');
  assertUI(dialog, '导入账号应打开弹窗');
  assertUI(dialog.querySelector('[data-ck=OSID]') && document.getElementById('main').textContent.includes('缺 OSID'), '逐项导入和账号状态均覆盖 OSID');
  let indexInput = dialog.querySelector('[data-name=authuser]');
  assertUI(indexInput?.value === '0' && indexInput.type === 'number', '导入默认使用 0 号账号');
  indexInput.value = '10';
  dialog.querySelector('[data-act=ok]').click();
  await Promise.resolve(); await Promise.resolve();
  assertUI(dialog.querySelector('[role=alert]').textContent.length > 0, '非法账号序号应在弹窗中提示');
  dialog.querySelector('[data-act=cancel]').click();
  await importTask;
  const originalFetch = window.fetch;
  window.fetch = async url => {
    assertUI(url === 'api/proxies', '编辑账号应先读取可选出口');
    return {status: 200, json: async () => ({items: [{id: 7, name: '已绑定出口', enabled: true}]})};
  };
  const editTask = editCookieAcct(1, '主账号', '', 1, 7);
  await new Promise(resolve => setTimeout(resolve, 0));
  dialog = document.querySelector('.modal-overlay');
  assertUI(dialog, '读取可选出口后应打开编辑账号弹窗');
  indexInput = dialog.querySelector('[data-name=authuser]');
  assertUI(indexInput?.value === '1', '编辑显示保存的账号序号');
  assertUI(dialog.querySelector('[data-name=proxy_id]')?.value === '7', '编辑显示当前账号出口');
  dialog.querySelector('[data-act=cancel]').click();
  await editTask;
  window.fetch = originalFetch;
  document.querySelectorAll('nav button').forEach(button => {
    button.classList.toggle('active', button.dataset.page === 'cookies');
  });
  const states = [
    { ok: true, fetched_at: 1792080000, five_hour: { remain_percent: 37, reset_at: 1792093504 }, weekly: { remain_percent: 87, reset_at: 1792583104 } },
    { ok: true, cached: true, fetched_at: 1792080000, five_hour: { remain_percent: 0, reset_at: 1792093504 }, weekly: { remain_percent: 13, reset_at: 1792583104 } },
    { ok: false, error: '取 XSRF token 失败，请检查账号登录态与出口连接' },
    { ok: true, fetched_at: 1792080000, five_hour: { remain_percent: 100, reset_at: 1792093504 } },
  ];
  document.querySelectorAll('[data-quota-id]').forEach((cell, index) => {
    cell.querySelector('.quota-result').replaceChildren(renderAccountQuota(states[index], index === 1 ? '连接超时' : ''));
    const result = cell.querySelector('.quota-result').getBoundingClientRect();
    const button = cell.querySelector('.quota-refresh');
    const rect = button.getBoundingClientRect();
    if (mobileNavViewport.matches) {
      assertUI(rect.top >= result.bottom && rect.height >= 44 && button.querySelector('.quota-refresh-text').getClientRects().length > 0, '手机刷新按钮在额度下方，保留可触摸文字入口');
    } else {
      assertUI(rect.left > result.right && Math.abs(rect.top - result.top) <= 1 && button.querySelector('.quota-refresh-text').getClientRects().length === 0, '桌面图标在额度信息右上角');
    }
  });
  assertUI(document.querySelectorAll('.accounts-table .quota-cell').length === 4, '每个账号应有额度区域');
  assertUI(!document.querySelector('#main script'), '账号标签不能注入脚本');
  const main = document.getElementById('main');
  assertUI(main.scrollWidth <= main.clientWidth + 1, '表格只能在自身容器内横向滚动');
  if (window.innerWidth <= 600) {
    const quota = document.querySelector('.accounts-table .quota-cell').getBoundingClientRect();
    assertUI(quota.left >= 0 && quota.right <= window.innerWidth, '手机额度必须直接可见');
  }
  const surface = new URLSearchParams(location.search).get('surface') || 'cookies';
  if (surface === 'settings') {
    main.innerHTML = renderSettingsPage({ key: 'sk-example-only', locked: false });
    document.getElementById('rtCfgForm').innerHTML = renderRuntimeConfig({
      strict_model: true, strict_model_cooldown_min: 300, video_poll_attempts: 45, video_poll_interval_sec: 8, quota_aware_pick: true, quota_poll_interval_sec: 60, default_model: 'gemini-3.6-flash', retry_attempts: 3,
      request_timeout_sec: 180, max_prompt_bytes: 128000, impersonate: 'chrome_146', image_upscale: true,
      single_turn_protocol: 'process_session',
    }, ['gemini-3.6-flash']);
    assertUI(document.getElementById('rt_image_upscale')?.checked, '原图设置应回显已保存的值');
    const protocol = document.getElementById('rt_single_turn_protocol');
    assertUI(protocol?.value === 'process_session' && protocol.options.length === 2, '协议选择应独立于模型列表并回显保存值');
    const cooldown = document.getElementById('rt_strict_model_cooldown_min');
    assertUI(cooldown?.value === '300' && cooldown.min === '0' && cooldown.max === '10080', '设置页应提供模型冷却分钟数及合法范围');
    document.getElementById('pageTitle').textContent = '设置';
  } else if (surface === 'about') {
    let releaseCalls = 0;
    let state = 'new';
    let cancelled = false;
    window.fetch = async (url, options) => {
      if (url === '../') return {ok: true, json: async () => ({version: '0.2.0'})};
      assertUI(url === 'https://api.github.com/repos/Yoyo-514/GemRelay/releases/latest', '只查询 GemRelay 发布信息');
      assertUI(options.credentials === 'omit' && options.referrerPolicy === 'no-referrer' && !options.headers, '更新请求不带本地凭证');
      releaseCalls++;
      if (state === 'waiting') return new Promise((_, reject) => {
        options.signal.addEventListener('abort', () => { cancelled = true; reject(options.signal.reason); }, {once: true});
      });
      if (state === 'failed') return {ok: false, status: 403};
      return {ok: true, json: async () => ({tag_name: state === 'new' ? 'v0.10.0' : 'v0.2.0'})};
    };
    await switchPage('about');
    const button = main.querySelector('[data-about-version]');
    assertUI(releaseCalls === 0 && button.dataset.aboutVersion === '0.2.0', '打开关于页只读取本地版本');
    assertUI(main.querySelector('a[href="https://github.com/Yoyo-514/GemRelay"]'), '关于页使用项目自身仓库');
    const check = async () => {
      button.click();
      await new Promise(resolve => setTimeout(resolve, 0));
      return document.getElementById('updateStatus').textContent;
    };
    assertUI((await check()).includes('有新版本 v0.10.0'), '版本号应按数字比较');
    state = 'current';
    assertUI((await check()).includes('当前已是最新版本'), '同版本应显示最新');
    state = 'failed';
    assertUI((await check()).includes('检查失败') && !button.disabled, '检查失败后允许重试');
    state = 'waiting';
    button.click();
    assertUI(button.disabled, '请求进行中禁用重复检查');
    await switchPage('about', true);
    assertUI(cancelled && releaseCalls === 4 && !main.querySelector('[data-about-version]').disabled, '刷新取消在途请求且不自动重查');
    window.fetch = originalFetch;
  } else if (surface === 'logs') {
    const items = [
      {id: 51, time: '20:42:03', level: 'INFO', source: 'db', message: '服务启动，数据库已连接', raw: '[20:42:03] [db] 服务启动，数据库已连接'},
      {id: 52, time: '20:42:26', level: 'WARN', source: 'rotate', message: '账号 #12 返回 HTTP 429', raw: '[20:42:26] [rotate] 账号 #12 返回 HTTP 429'},
      {id: 53, time: '20:43:12', level: 'ERROR', source: 'media', message: '下载失败：<script>fixture</script>', raw: '[20:43:12] [media] 下载失败：<script>fixture</script>'},
    ];
    let cleared = false, waiting = false, aborted = false;
    window.fetch = async (url, options) => {
      if (options.method === 'DELETE') { cleared = true; return {status: 200, json: async () => ({ok: true})}; }
      const query = new URL(url, 'http://localhost/').searchParams;
      if (waiting) return new Promise((_, reject) => {
        options.signal.addEventListener('abort', () => { aborted = true; reject(options.signal.reason); }, {once: true});
      });
      return {status: 200, json: async () => ({items: cleared ? [] : items.filter(entry => !query.get('level') || entry.level === query.get('level'))})};
    };
    await switchPage('logs');
    const filter = main.querySelector('#logFilters');
    main.querySelector('#logAutoRefresh').click();
    assertUI(main.querySelectorAll('#logTable tbody tr').length === 3 && !main.querySelector('script'), '日志显示三种级别并转义内容');
    filter.elements.level.value = 'WARN';
    await refreshLogs();
    assertUI(main.querySelectorAll('#logTable tbody tr').length === 1 && main.textContent.includes('429'), '级别作为请求筛选参数');
    const clearing = clearLogs();
    assertUI(document.querySelector('[aria-label="清空系统日志？"]'), '清空必须经用户确认');
    document.querySelector('.modal-overlay [data-act=ok]').click();
    await clearing;
    assertUI(cleared && main.textContent.includes('没有日志') && main.querySelector('#copyLogs').disabled, '清空后显示无日志状态');
    document.querySelector('#toastStack [data-close]').click();
    waiting = true;
    const pending = refreshLogs();
    stopLogsPage();
    await pending;
    assertUI(aborted, '离开日志页中止在途查询');
    cleared = false;
    waiting = false;
    await switchPage('logs', true);
    main.querySelector('#logAutoRefresh').click();
    window.fetch = originalFetch;
  } else if (surface === 'proxies') {
    main.innerHTML = renderProxyPool({ items: [
      { id: 1, name: '住宅出口', url: 'http://proxy.example:8080', enabled: true, fail_count: 0, last_error: '' },
      { id: 2, name: '备用出口', url: 'socks5://backup.example:1080', enabled: false, fail_count: 5, last_error: '连接超时，请检查出口后重试' },
    ] });
    labelTableCells(main);
    document.getElementById('pageTitle').textContent = '代理池';
  }
  const drawer = document.getElementById('mobileNav');
  const trigger = document.getElementById('menuTrigger');
  const nav = document.querySelector('#sidebar nav');
  if (mobileNavViewport.matches) {
    const topbar = document.querySelector('.topbar');
    assertUI(!drawer.open && drawer.contains(nav) && nav.getClientRects().length === 0, '手机上隐藏抽屉并移除底部导航');
    assertUI(getComputedStyle(topbar).position === 'fixed' && main.getBoundingClientRect().top >= topbar.getBoundingClientRect().bottom, '顶栏固定且正文首行未被遮挡');
    if (surface === 'drawer') {
      scrollTo(0, 120);
      assertUI(scrollY > 0 && topbar.getBoundingClientRect().top === 0, '正文滚动时顶栏留在视口顶部');
      trigger.click();
      assertUI(drawer.matches(':modal') && trigger.getAttribute('aria-expanded') === 'true', '打开原生模态抽屉并同步展开状态');
      const close = drawer.querySelector('.drawer-close');
      assertUI(document.activeElement === close, '抽屉打开时聚焦关闭按钮');
      assertUI(drawer.querySelector('.logout-btn').getClientRects().length > 0, '移动端可从抽屉退出登录');
      main.focus();
      assertUI(document.activeElement === close, '后台内容不可获得焦点');
      close.click();
      assertUI(!drawer.open && trigger.getAttribute('aria-expanded') === 'false' && document.activeElement === trigger, '关闭后返回菜单按钮');
      trigger.click();
      window.fetch = async () => ({ok: true, json: async () => ({version: '0.2.0'})});
      await navigateFromSidebar('about');
      window.fetch = originalFetch;
      assertUI(!drawer.open && scrollY === 0 && document.activeElement === main && nav.querySelector('[aria-current=page]').dataset.page === 'about', '选页收起抽屉、回到顶部并标记当前位置');
      trigger.click();
      await Promise.all(drawer.getAnimations().map(animation => animation.finished));
    }
  } else {
    assertUI(!drawer.contains(nav) && nav.getClientRects().length > 0 && trigger.getClientRects().length === 0, '桌面保持原侧栏且隐藏抽屉按钮');
  }
  if (surface !== 'drawer') nav.querySelectorAll('button').forEach(button => button.classList.toggle('active', button.dataset.page === surface));
  assertUI(main.scrollWidth <= main.clientWidth + 1, '业务页面不能横向溢出');
  document.documentElement.dataset.testStatus = 'passed';
  document.documentElement.dataset.testViewport = `${window.innerWidth}x${window.innerHeight}`;
} catch (error) {
  document.documentElement.dataset.testStatus = 'failed';
  document.documentElement.dataset.testError = error.message;
  throw error;
}
})();
