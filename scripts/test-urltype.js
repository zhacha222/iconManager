// URL 类型切换专项测试（NAS内部 / 外部链接 的界面与提交 payload）
const fs = require('fs');
const vm = require('vm');

const html = fs.readFileSync(process.argv[2], 'utf8');
const code = html.match(/<script[^>]*>([\s\S]*?)<\/script>/)[1];

function makeCtx(c) {
  return { fillStyle: '', strokeStyle: '', lineWidth: 1, clearRect() {}, fillRect() {}, beginPath() {}, moveTo() {}, lineTo() {}, stroke() {}, strokeRect() {}, rect() {}, fill() {}, drawImage() {} };
}

const els = {};
const radios = []; // {name, value, checked, handlers}
function makeEl(id) {
  const e = {
    id, value: '', textContent: '', innerHTML: '', className: '', disabled: false,
    width: 256, height: 256, dataset: {}, style: {}, checked: false,
    clientWidth: 480, clientHeight: 380,
    _handlers: {},
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    addEventListener(ev, fn) { (this._handlers[ev] ||= []).push(fn); },
    click() { return Promise.all((this._handlers.click || []).map(f => f({ preventDefault() {} }))); },
    focus() {},
    getBoundingClientRect() { return { left: 0, top: 0, width: this.width, height: this.height }; },
  };
  if (id === 'cropCanvas' || id === 'cropPrev') { e._ctx = makeCtx(e); e.getContext = () => e._ctx; e.toDataURL = () => 'data:image/png;base64,X'; }
  return e;
}
const getEl = id => els[id] || (els[id] = makeEl(id));

let capturedPost = null, toastMsg = null;
let serviceResp = null;

const documentStub = {
  baseURI: 'https://nas/cgi/ThirdParty/iconManager/index.cgi/',
  querySelector(sel) {
    // input[name=fUrlType]:checked 或 [value="1"]
    const mChecked = sel.match(/^input\[name=(\w+)\]:checked$/);
    if (mChecked) return radios.find(r => r.name === mChecked[1] && r.checked) || null;
    const mVal = sel.match(/^input\[name=(\w+)\]\[value="?([^"\]]+)"?\]$/);
    if (mVal) {
      let r = radios.find(r => r.name === mVal[1] && r.value === mVal[2]);
      if (!r) { r = { name: mVal[1], value: mVal[2], checked: false, _h: [] }; radios.push(r); }
      r.addEventListener = (ev, fn) => { r._h.push(fn); };
      r.fireChange = () => { r._h.forEach(f => f()); };
      return r;
    }
    if (sel.startsWith('#')) return getEl(sel.slice(1));
    return makeEl(sel);
  },
  querySelectorAll(sel) {
    const m = sel.match(/^input\[name=(\w+)\]$/);
    if (m) return radios.filter(r => r.name === m[1]);
    return [];
  },
  createElement: () => { const c = makeEl('tmp' + Math.random()); c.getContext = () => makeCtx(c); c.toDataURL = () => 'data:image/png;base64,X'; return c; },
  body: { classList: { toggle() {} } },
};
// 预置两个 radio（与 HTML 中一致：1=NAS内部 默认 checked，2=外部链接）
const r1 = documentStub.querySelector('input[name=fUrlType][value="1"]');
const r2 = documentStub.querySelector('input[name=fUrlType][value="2"]');
r1.checked = true;

const sandbox = {
  console, URL, encodeURIComponent, decodeURIComponent, setTimeout, clearTimeout, Promise, Date, Math, JSON, Object, Array, String, Number, Boolean, RegExp, Error,
  localStorage: { getItem: () => null, setItem: () => {} },
  window: null, addEventListener() {}, removeEventListener() {},
  document: documentStub,
  $: sel => sel.startsWith('#') ? getEl(sel.slice(1)) : makeEl(sel),
  $$: () => [],
  Image: function () { const s = this; this.naturalWidth = 200; this.naturalHeight = 200; setTimeout(() => s.onload && s.onload(), 0); },
  toast: m => { toastMsg = m; },
  confirmBox: async () => true,
  fetch: async (url, opts) => {
    if (opts && opts.method === 'POST') {
      capturedPost = { url: String(url), body: JSON.parse(opts.body) };
      return { ok: true, headers: { get: () => 'application/json' }, json: async () => ({ ok: true }) };
    }
    if (String(url).includes('/api/service')) {
      return { ok: true, headers: { get: () => 'application/json' }, json: async () => serviceResp };
    }
    return { ok: true, headers: { get: () => 'application/json' }, json: async () => ({ data: [], total: 0, enabled: 0, disabled: 0 }) };
  },
};
sandbox.window = sandbox;
vm.createContext(sandbox);
vm.runInContext(code, sandbox);

let pass = 0, fail = 0;
const ok = (cond, msg) => { if (cond) { pass++; console.log('  ✅ ' + msg); } else { fail++; console.log('  ❌ FAIL: ' + msg); } };
const setUrlType = v => {
  r1.checked = v === '1'; r2.checked = v === '2';
  (v === '1' ? r1 : r2).fireChange();
};
const save = async () => { capturedPost = null; getEl('toast').textContent = ''; toastMsg = null; await getEl('btnSave').click(); await new Promise(r => setTimeout(r, 20)); };

(async () => {
  console.log('=== 1. 新增默认 NAS内部 ===');
  vm.runInContext('openNew()', sandbox);
  ok(r1.checked && getEl('rowExtUrl').style.display === 'none', '默认 NAS内部：外部链接框隐藏');
  ok(getEl('rowPort').style.display === '' && getEl('rowPath').style.display === '', '端口和路径框显示');
  ok(getEl('fType').disabled === false, '打开方式可编辑');

  console.log('=== 2. 切到外部链接：出现专用框 ===');
  setUrlType('2');
  ok(getEl('rowExtUrl').style.display === '', '「外部链接地址」输入框显示');
  ok(getEl('rowPort').style.display === 'none' && getEl('rowPath').style.display === 'none', '访问端口和内部路径框隐藏');
  ok(getEl('fType').value === 'url' && getEl('fType').disabled === true, '打开方式强制为新标签页并禁用');

  console.log('=== 3. 填外部链接保存 ===');
  getEl('fName').value = 'testext';
  getEl('fTitle').value = '测试外部';
  getEl('fExtUrl').value = 'https://example.com:8443/panel';
  getEl('fFullUrl').value = 'https://pub.example.com/';
  await save();
  ok(capturedPost && capturedPost.url.endsWith('/api/create'), '向 /api/create 发请求');
  if (capturedPost) {
    const b = capturedPost.body;
    const expUrl = 'http://' + String.fromCharCode(36) + '{host}/cgi/ThirdParty/iconManager/index.cgi/jump?to=' + encodeURIComponent('https://example.com:8443/panel'); ok(b.url === expUrl, 'url 为本机跳转地址');
    ok(b.type === 'url', 'type 为 url');
    ok(b.full_url === 'https://pub.example.com/', 'full_url 已随请求提交（当前: ' + b.full_url + '）');
  }

  console.log('=== 4. 外部链接格式错误应拦截 ===');
  getEl('fExtUrl').value = 'example.com/noproto';
  await save();
  ok(!capturedPost, '未发送请求');
  ok(getEl('toast').textContent.includes('http'), '提示需以 http/https 开头（' + getEl('toast').textContent + '）');

  console.log('=== 5. 切回 NAS内部保存端口链接 ===');
  vm.runInContext('openNew()', sandbox);
  setUrlType('1');
  getEl('fName').value = 'ql'; getEl('fTitle').value = '青龙';
  getEl('fPort').value = '5700'; getEl('fPath').value = '/';
  getEl('fFullUrl').value = 'https://ql.example.com';
  await save();
  ok(capturedPost, '已发送请求');
  if (capturedPost) {
    ok(capturedPost.body.url === 'http://${host}:5700/', '内部链接 url = http://${host}:5700/（实际: ' + capturedPost.body.url + '）');
    ok(capturedPost.body.full_url === 'https://ql.example.com', '自定义 URL 保存进 full_url');
  }

  console.log('=== 6. NAS内部填完整网址应拦截 ===');
  getEl('fPath').value = 'https://example.com';
  await save();
  ok(!capturedPost && getEl('toast').textContent.includes('相对路径'), 'NAS内部拒绝 http(s) 完整网址（' + getEl('toast').textContent + '）');

  console.log('=== 7. 编辑外部链接图标回显 ===');
  serviceResp = { service_name: 'customIcon.ext1', title: '外部', type: 'url', url: 'http://\System.Management.Automation.Internal.Host.InternalHost/cgi/ThirdParty/iconManager/index.cgi/jump?to=' + encodeURIComponent('https://agg.zhacha.ccwu.cc/#agg'), full_url: 'https://full.bar', is_admin: true, icon_url: '' };
  await vm.runInContext('openEdit("customIcon.ext1")', sandbox);
  ok(r2.checked && getEl('fExtUrl').value === 'https://agg.zhacha.ccwu.cc/#agg', '外部链接图标编辑时自动选中「外部链接」并填入 fExtUrl');
  ok(getEl('fFullUrl').value === 'https://full.bar', '自定义 URL 正确回显');

  console.log('=== 8. 编辑 NAS内部图标回显端口与路径 ===');
  serviceResp = { service_name: 'customIcon.7ma出行', title: '7ma出行', type: 'url', url: 'http://${host}:24321/', full_url: '', is_admin: true, icon_url: '' };
  await vm.runInContext('openEdit("customIcon.7ma出行")', sandbox);
  ok(r1.checked && getEl('fPort').value === '24321' && getEl('fPath').value === '/', '内部链接拆出端口 24321 与路径 /');

  console.log(`\n结果: 通过 ${pass} 项，失败 ${fail} 项`);
  process.exit(fail ? 1 : 0);
})();
