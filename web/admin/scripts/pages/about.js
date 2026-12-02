const PROJECT_REPO = 'Yoyo-514/GemRelay';
const PROJECT_GITHUB = `https://github.com/${PROJECT_REPO}`;
let aboutUpdateCheck = null;

async function loadAboutPage() {
  const response = await fetch('../');
  if (!response.ok) throw new Error(`读取服务版本失败（HTTP ${response.status}）`);
  const {version} = await response.json();
  return renderAboutPage(version);
}

function renderAboutPage(version) {
  return `<section class="panel" aria-labelledby="aboutTitle">
    <h2 id="aboutTitle">GemRelay</h2>
    <p class="lede">将 Gemini 网页端接入 OpenAI、Gemini 原生 API 和 MCP 客户端。</p>
    <p>当前版本：<strong>${escapeHtml(version)}</strong></p>
    <div class="row about-actions">
      <button class="btn primary" type="button" data-about-version="${escapeHtml(version)}"
        aria-describedby="updateStatus" onclick="checkAboutUpdate(this)">检查更新</button>
      <a class="btn muted" href="${PROJECT_GITHUB}" target="_blank" rel="noopener noreferrer">GitHub 仓库</a>
      <a class="btn muted" href="${PROJECT_GITHUB}/releases" target="_blank" rel="noopener noreferrer">发布记录</a>
    </div>
    <p class="lede" id="updateStatus" role="status">点击检查更新，从 GitHub 读取最新发布版本。</p>
  </section>`;
}

// GitHub 的 latest 端点返回稳定版；本地预发布版本低于同版本号的稳定版。
function compareRelease(current, latest) {
  const parse = value => typeof value === 'string' && /^v?(\d+)\.(\d+)\.(\d+)(-[\w.-]+)?(?:\+[\w.-]+)?$/.exec(value);
  const a = parse(current);
  const b = parse(latest);
  if (!a || !b) throw new Error('发布版本格式无效');
  for (let i = 1; i <= 3; i++) {
    const order = Math.sign(Number(a[i]) - Number(b[i]));
    if (order) return order;
  }
  return Number(Boolean(b[4])) - Number(Boolean(a[4]));
}

function stopAboutUpdateCheck() {
  aboutUpdateCheck?.abort();
  aboutUpdateCheck = null;
}

async function checkAboutUpdate(button) {
  const status = document.getElementById('updateStatus');
  const request = new AbortController();
  aboutUpdateCheck = request;
  button.disabled = true;
  status.textContent = '正在检查 GitHub 发布版本…';
  try {
    const response = await fetch(`https://api.github.com/repos/${PROJECT_REPO}/releases/latest`, {
      credentials: 'omit', referrerPolicy: 'no-referrer',
      signal: AbortSignal.any([request.signal, AbortSignal.timeout(10000)]),
    });
    if (!response.ok) throw new Error(`GitHub 返回 HTTP ${response.status}`);
    const {tag_name: latest} = await response.json();
    if (request.signal.aborted) return;
    const order = compareRelease(button.dataset.aboutVersion, latest);
    status.textContent = order < 0 ? `有新版本 ${latest}，可前往发布记录下载。`
      : order > 0 ? `当前版本高于最新发布版 ${latest}。` : `当前已是最新版本 ${latest}。`;
  } catch (error) {
    if (request.signal.aborted) return;
    const reason = error.name === 'TimeoutError' ? '连接 GitHub 超时' : error.message;
    status.textContent = `检查失败：${reason}。可重试或打开发布记录。`;
  } finally {
    if (aboutUpdateCheck === request) {
      aboutUpdateCheck = null;
      button.disabled = false;
    }
  }
}
