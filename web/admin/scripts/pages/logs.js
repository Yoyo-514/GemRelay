const LOG_LEVELS = {INFO: 'muted', WARN: 'warn', ERROR: 'fail'};
let logForm = null;
let logRequest = null;
let logTimer;
let visibleLogEntries = [];

function loadLogsPage() {
  return `<section class="panel" aria-label="系统日志筛选与结果">
    <p class="lede">当前进程最多保留 1000 条日志。面板隐藏凭据、网络错误和上游响应中的原始详情。</p>
    <form class="controls logs-filters" id="logFilters" role="search" aria-label="筛选系统日志">
      <label>来源 <input type="search" name="source" placeholder="如 rotate" autocomplete="off"></label>
      <label>级别 <select name="level"><option value="">全部</option><option>INFO</option><option>WARN</option><option>ERROR</option></select></label>
      <label>条数 <select name="tail"><option>50</option><option selected>100</option><option>250</option><option>500</option></select></label>
      <label>关键词 <input type="search" name="q" placeholder="搜索日志" autocomplete="off"></label>
      <button class="btn primary" type="submit">筛选并刷新</button>
    </form>
    <div class="row logs-actions">
      <label><input id="logAutoRefresh" type="checkbox" checked> 每 2 秒刷新</label>
      <button class="btn muted" id="copyLogs" type="button" disabled>复制当前结果</button>
      <button class="btn muted" id="clearLogs" type="button">清空缓冲</button>
    </div>
    <p class="lede" id="logStatus" role="status">正在读取日志…</p>
    <div class="table-scroll">
      <table id="logTable" aria-label="系统日志结果">
        <colgroup><col style="width:92px"><col style="width:86px"><col style="width:112px"><col></colgroup>
        <thead><tr><th scope="col">时间</th><th scope="col">级别</th><th scope="col">来源</th><th scope="col">内容</th></tr></thead>
        <tbody></tbody>
      </table>
    </div>
  </section>`;
}

function stopLogsPage() {
  clearTimeout(logTimer);
  logRequest?.abort();
  logRequest = null;
  logForm = null;
  visibleLogEntries = [];
}

function startLogsPage() {
  logForm = document.getElementById('logFilters');
  logForm.addEventListener('submit', event => { event.preventDefault(); refreshLogs(); });
  logForm.addEventListener('change', () => refreshLogs());
  document.getElementById('logAutoRefresh').addEventListener('change', scheduleLogRefresh);
  document.getElementById('copyLogs').addEventListener('click', copyLogs);
  document.getElementById('clearLogs').addEventListener('click', clearLogs);
  return refreshLogs();
}

function scheduleLogRefresh() {
  clearTimeout(logTimer);
  if (logForm && !document.hidden && document.getElementById('logAutoRefresh').checked) {
    logTimer = setTimeout(refreshLogs, 2000);
  }
}

document.addEventListener('visibilitychange', () => {
  if (document.hidden) clearTimeout(logTimer);
  else if (logForm && document.getElementById('logAutoRefresh').checked) refreshLogs();
});

async function refreshLogs() {
  if (!logForm) return;
  clearTimeout(logTimer);
  logRequest?.abort();
  const request = new AbortController();
  logRequest = request;
  const query = new URLSearchParams(new FormData(logForm));
  const status = document.getElementById('logStatus');
  const table = document.getElementById('logTable');
  try {
    const data = await api(`api/logs?${query}`, {signal: request.signal});
    if (request.signal.aborted) return;
    if (data.error) throw new Error(data.error);
    const entries = data.items;
    if (entries.length !== visibleLogEntries.length || entries.some((entry, i) => entry.id !== visibleLogEntries[i].id)) {
      table.tBodies[0].innerHTML = [...entries].reverse().map(e => `<tr>
        <td class="num">${escapeHtml(e.time)}</td><td><span class="badge ${LOG_LEVELS[e.level] || 'muted'}">${escapeHtml(e.level)}</span></td>
        <td>${escapeHtml(e.source)}</td><td class="log-message">${escapeHtml(e.message)}</td>
      </tr>`).join('');
      labelTableCells(table.parentElement.parentElement);
    }
    visibleLogEntries = entries;
    const message = entries.length ? `显示 ${entries.length} 条，最新在前。` : '当前筛选下没有日志。';
    if (status.textContent !== message) status.textContent = message;
    document.getElementById('copyLogs').disabled = !entries.length;
  } catch (error) {
    if (!request.signal.aborted) status.textContent = '读取失败：' + error.message;
  } finally {
    if (logRequest === request) {
      logRequest = null;
      scheduleLogRefresh();
    }
  }
}

async function copyLogs() {
  try {
    await copyText(visibleLogEntries.map(entry => entry.raw).join('\n'));
    flash('已复制当前筛选结果');
  } catch (error) {
    flash('复制失败：' + error.message);
  }
}

async function clearLogs() {
  const form = logForm;
  const confirmed = await modalConfirm({title: '清空系统日志？', desc: '将清空当前进程的全部系统日志。请求记录和终端日志会保留。', confirmText: '清空日志', danger: true});
  if (!confirmed || form !== logForm) return;
  try {
    const result = await api('api/logs', {method: 'DELETE'});
    if (!result.ok) throw new Error(result.error);
    if (form !== logForm) return;
    flash('系统日志已清空');
    await refreshLogs();
  } catch (error) {
    flash('清空失败：' + error.message);
  }
}
