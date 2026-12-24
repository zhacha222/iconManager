// 裁剪器交互测试：模拟真实 DOM + Canvas，验证选框比例、拖动、缩放、导出坐标映射
const fs = require('fs');
const vm = require('vm');

const html = fs.readFileSync(process.argv[2], 'utf8');
const code = html.match(/<script[^>]*>([\s\S]*?)<\/script>/)[1];

const drawCalls = [];
function makeCtx(canvas) {
  return {
    fillStyle: '', strokeStyle: '', lineWidth: 1,
    imageSmoothingEnabled: true, imageSmoothingQuality: '',
    clearRect(){}, fillRect(){}, beginPath(){}, moveTo(){}, lineTo(){}, stroke(){}, strokeRect(){}, rect(){}, fill(){},
    drawImage(...args) { drawCalls.push({ w: canvas.width, h: canvas.height, args }); },
  };
}

const els = {};
function makeEl(id) {
  const isCanvas = id === 'cropCanvas' || id === 'cropPrev';
  const e = {
    id, value: '', textContent: '', innerHTML: '', className: '', disabled: false,
    width: 256, height: 256, dataset: {}, style: {}, checked: false,
    _handlers: {},
    clientWidth: 480, clientHeight: 380,
    classList: { _s: new Set(), add(c){ this._s.add(c); }, remove(c){ this._s.delete(c); }, toggle(){}, contains(c){ return this._s.has(c); } },
    addEventListener(ev, fn) { (this._handlers[ev] ||= []).push(fn); },
    removeEventListener() {},
    fire(ev, arg) { return (this._handlers[ev] || []).map(f => f(arg || { preventDefault(){}, target: e })); },
    getBoundingClientRect() { return { left: 0, top: 0, width: this.width, height: this.height }; },
    focus() {},
  };
  if (isCanvas) { e._ctx = makeCtx(e); e.getContext = () => e._ctx; e.toDataURL = () => 'data:image/png;base64,CROPPED'; }
  return e;
}
const getEl = id => els[id] || (els[id] = makeEl(id));

let lastCreated = [];
let tmpN = 0;
const docCreate = () => { const c = makeEl('tmp' + (++tmpN)); c._ctx = makeCtx(c); c.getContext = () => c._ctx; c.toDataURL = () => 'data:image/png;base64,CROPPED'; lastCreated.push(c); return c; };

const sandbox = {
  console, URL, encodeURIComponent, decodeURIComponent,
  setTimeout, clearTimeout, Promise, Date, Math, JSON, Object, Array, String, Number, Boolean, RegExp, Error,
  localStorage: { getItem: () => null, setItem: () => {} },
  window: null,
  document: {
    baseURI: 'https://nas/cgi/ThirdParty/iconManager/index.cgi/',
    querySelector: s => s.startsWith('#') ? getEl(s.slice(1)) : (els[s] || (els[s] = makeEl(s))),
    querySelectorAll: () => [],
    createElement: docCreate,
  },
  $: sel => sel.startsWith('#') ? getEl(sel.slice(1)) : makeEl(sel),
  $$: () => [],
  Image: function() {
    const self = this;
    this.naturalWidth = 400; this.naturalHeight = 200;
    this.width = 400; this.height = 200;
    setTimeout(() => { if (self.onload) self.onload(); }, 0);
  },
  fetch: async () => ({ ok: true, headers: { get: () => 'application/json' }, json: async () => ({ data: [], total: 0 }) }),
  toast: () => {},
};
sandbox.window = sandbox;
sandbox.addEventListener = () => {};
vm.createContext(sandbox);
vm.runInContext(code, sandbox, { filename: 'page.js' });

const assert = (cond, msg) => { if (!cond) { console.error('❌ FAIL:', msg); process.exit(1); } console.log('  ✅', msg); };

setTimeout(async () => {
  console.log('=== 1. 打开裁剪器（400×200 图片）===');
  let result = null;
  vm.runInContext('openCropper("data:image/png;base64,FAKE", u => { window.__result = u; })', sandbox);
  await new Promise(r => setTimeout(r, 30));

  const geom = vm.runInContext('cropGeom', sandbox);
  const sel = vm.runInContext('cropSel', sandbox);
  console.log('  几何:', JSON.stringify(geom));
  console.log('  初始选框:', JSON.stringify(sel));
  assert(Math.abs(sel.size - Math.min(geom.dispW, geom.dispH) * 0.8) < 0.01, '初始选框为正方形且占 80%');
  assert(geom.dispW === 480 && Math.abs(geom.dispH - 240) < 0.01, '400×200 图片在 480×380 内等比显示为 480×240');

  console.log('\n=== 2. 拖动选框移动（向右下 +50,+30，但不能超出图片）===');
  vm.runInContext('cropDrag = { mode: "move", sx: 100, sy: 100, sel: Object.assign({}, cropSel) }', sandbox);
  vm.runInContext('applyCropDrag({x: 150, y: 110})', sandbox);
  const s2 = vm.runInContext('cropSel', sandbox);
  assert(Math.abs(s2.size - sel.size) < 0.01, '移动时选框大小不变');
  assert(Math.abs(s2.x - (sel.x + 50)) < 0.01 && Math.abs(s2.y - (sel.y + 10)) < 0.01, '移动位置准确');

  console.log('\n=== 3. 拖右下角手柄放大（保持 1:1）===');
  vm.runInContext('cropDrag = { mode: "se", sx: 0, sy: 0, sel: Object.assign({}, cropSel) }', sandbox);
  vm.runInContext('applyCropDrag({x: cropSel.x + cropSel.size + 50, y: cropSel.y + cropSel.size})', sandbox);
  const s3 = vm.runInContext('cropSel', sandbox);
  assert(Math.abs(s3.size - s2.size) > 5, '拖 se 手柄改变了选框大小');
  console.log('  缩放后选框:', JSON.stringify(s3));

  console.log('\n=== 4. 点击「确定裁剪」导出 ===');
  drawCalls.length = 0;
  vm.runInContext('$("#cropOk").fire("click")', sandbox);
  assert(vm.runInContext('window.__result', sandbox) === 'data:image/png;base64,CROPPED', '回调返回裁剪后的 256 PNG dataURL');
  const cd = drawCalls.find(d => d.w === 256 && d.h === 256);
  assert(cd, '用 256×256 画布绘制');
  if (cd) {
    const a = cd.args;
    console.log('  drawImage 参数:', a.slice(1).map(v => Math.round(v * 100) / 100));
    assert(a[1] >= 0 && a[2] >= 0, '源裁剪坐标非负');
    assert(Math.abs(a[3] - a[4]) < 0.01, '源裁剪区域为正方形（不变形）');
    assert(a[3] <= 401 && a[3] <= 401, '源裁剪区域不超出原图宽高');
    assert(a[5] === 0 && a[6] === 0 && a[7] === 256 && a[8] === 256, '输出目标为 256×256');
  }

  console.log('\n=== 5. 不裁剪直接用 ===');
  vm.runInContext('openCropper("data:image/png;base64,RAW", u => { window.__result = u; })', sandbox);
  await new Promise(r => setTimeout(r, 30));
  vm.runInContext('$("#cropRaw").fire("click")', sandbox);
  assert(vm.runInContext('window.__result', sandbox) === 'data:image/png;base64,RAW', '「不裁剪直接用」返回原图');

  console.log('\n全部通过 ✅');
}, 50);
