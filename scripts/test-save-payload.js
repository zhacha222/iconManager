// 端到端测试「编辑 → 保存」前端逻辑（无需浏览器、无需后端）。
//
// 用法：node scripts/test-save-payload.js <包含页面的 html 文件路径>
//   例如先从 ui.go 提取 indexHTML 存成 html，或从线上抓首页 HTML。
//
// 做什么：用最小 DOM stub 执行页面真实的 JS，调用真实的 openEdit()，改端口后
//         点击真实的 btnSave click 处理函数，拦截它发出的 POST payload 并校验
//         title / service_name / url 三个关键字段。
//
// 背景：2026-12 两次「编辑保存失败」都是前端 payload 组装问题（一次 service_name
//       被剥了前缀、一次 title 字段被误删），而 Go 编译器和后端接口测试都发现不了。
//       在部署前跑这个脚本可以挡住这类问题。
//
const fs = require('fs');
const vm = require('vm');

const htmlPath = process.argv[2];
const html = fs.readFileSync(htmlPath, 'utf8');
const m = html.match(/<script[^>]*>([\s\S]*?)<\/script>/);
if (!m) { console.error('未找到 script'); process.exit(1); }
const code = m[1];

// ---- 最小 DOM ----
const els = {};
function makeEl(id) {
  const e = {
    id, value: '', textContent: '', innerHTML: '', className: '', disabled: false,
    dataset: {}, style: {}, checked: false,
    _handlers: {},
    classList: { add(){}, remove(){}, toggle(){}, contains(){ return false; } },
    addEventListener(ev, fn) { (this._handlers[ev] ||= []).push(fn); },
    click() { return Promise.all((this._handlers['click']||[]).map(f => f())); },
    focus() {},
    get files() { return []; },
  };
  return e;
}
function getEl(id) {
  if (!els[id]) els[id] = makeEl(id);
  return els[id];
}

let capturedPost = null;
let toastMsg = null;

const sandbox = {
  console,
  URL,
  encodeURIComponent,
  decodeURIComponent,
  setTimeout,
  clearTimeout,
  Promise,
  Date,
  Math,
  JSON,
  Array,
  Object,
  String,
  Number,
  Boolean,
  RegExp,
  Error,
  isNaN,
  parseInt,
  parseFloat,
  localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
  document: {
    baseURI: 'https://nas.example/cgi/ThirdParty/iconManager/index.cgi/',
    querySelector: (sel) => {
      // 处理 radio name=value 选择器
      const mm = sel.match(/^input\[name=(\w+)\]\[value="?([^"\]]+)"?\]$/);
      if (mm) {
        const key = 'radio:' + mm[1] + ':' + mm[2];
        if (!els[key]) els[key] = makeEl(key);
        return els[key];
      }
      const idm = sel.match(/^#(\w+)$/);
      if (idm) return getEl(idm[1]);
      return makeEl(sel);
    },
    querySelectorAll: () => [],
    createElement: () => makeEl('tmp' + Math.random()),
    body: { classList: { toggle(){} } },
  },
  $: (sel) => {
    if (sel.startsWith('#')) return getEl(sel.slice(1));
    return makeEl(sel);
  },
  $$: () => [],
  addEventListener: () => {},
  removeEventListener: () => {},
  toast: (msg, type) => { toastMsg = msg + ' (' + type + ')'; },
  confirmBox: async () => true,
  fetch: async (url, opts) => {
    if (opts && opts.method === 'POST') {
      capturedPost = { url: String(url), body: JSON.parse(opts.body) };
      return { ok: true, headers: { get: () => 'application/json' }, json: async () => ({ ok: true }) };
    }
    // GET /api/service?name=...
    const u = String(url);
    if (u.includes('/api/service')) {
      return {
        ok: true, headers: { get: () => 'application/json' },
        json: async () => ({
          id: 50, service_name: 'customIcon.7ma出行', title: '7ma出行',
          icon: 'ui/images/x.png', type: 'url',
          url: 'http://${host}:24321/', is_admin: true,
          icon_url: '/api/icon?f=ui/images/x.png'
        })
      };
    }
    return { ok: true, headers: { get: () => 'application/json' }, json: async () => ({ data: [], total: 0, enabled: 0, disabled: 0 }) };
  },
};
sandbox.window = sandbox;
vm.createContext(sandbox);
try {
  vm.runInContext(code, sandbox, { filename: 'page.js' });
} catch (e) {
  console.error('脚本执行异常:', e.message);
  process.exit(1);
}

(async () => {
  // 1. 模拟打开编辑（调用真实的 openEdit）
  try {
    await vm.runInContext("openEdit('customIcon.7ma出行')", sandbox);
  } catch (e) {
    console.error('openEdit 异常:', e.message);
  }
  console.log('openEdit 后输入框:');
  console.log('  fName  =', JSON.stringify(getEl('fName').value));
  console.log('  fTitle =', JSON.stringify(getEl('fTitle').value));
  console.log('  fPort  =', JSON.stringify(getEl('fPort').value));

  // 2. 模拟用户改端口
  getEl('fPort').value = '24322';

  // 3. 点击保存
  capturedPost = null; toastMsg = null;
  await getEl('btnSave').click();
  await new Promise(r => setTimeout(r, 30));

  console.log('\n=== 保存提交结果 ===');
  if (toastMsg) {
    console.log('  toast 提示:', toastMsg);
  }
  if (capturedPost) {
    console.log('  提交到:', capturedPost.url);
    console.log('  payload:', JSON.stringify(capturedPost.body));
    const b = capturedPost.body;
    const ok = b.title === '7ma出行' && b.service_name === 'customIcon.7ma出行' &&
               String(b.url).includes('24322');
    console.log('\n  校验:');
    console.log('    title 非空且正确 ->', b.title === '7ma出行' ? 'PASS' : 'FAIL (' + JSON.stringify(b.title) + ')');
    console.log('    service_name 完整 ->', b.service_name === 'customIcon.7ma出行' ? 'PASS' : 'FAIL (' + b.service_name + ')');
    console.log('    url 含新端口 24322 ->', String(b.url).includes('24322') ? 'PASS' : 'FAIL (' + b.url + ')');
    process.exit(ok ? 0 : 1);
  } else {
    console.log('  未发出保存请求（被前端拦截）-> FAIL');
    process.exit(1);
  }
})();
