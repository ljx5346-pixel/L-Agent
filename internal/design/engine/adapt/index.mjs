// 项目适配 Vite 插件：按 Go 侧生成的适配计划只读映射目标项目中的公共组件、主题与样式，
// 排除生产启动、真实写接口与认证初始化，并在组件依赖业务上下文时退回外观适配。
import fs from 'node:fs';
import path from 'node:path';

const SCHEMA_VERSION = 1;
const VIRTUAL_PREFIX = '\0myagent-adapt:';
const COMPONENT_TOKEN_PREFIX = 'myagent-adapt/component/';
const STYLE_TOKEN_PREFIX = 'myagent-adapt/style/';
const LOCAL_COMPONENT_MODULE = 'myagent-adapt/components';
const STYLE_MODULE = 'myagent-adapt/styles';
const APPEARANCE_MODULE = 'myagent-adapt/appearance';
const GALLERY_MODULE = 'myagent-adapt/gallery';
const PLAIN_GALLERY_MODULE = 'myagent-adapt/plain-gallery';
const BOOT_MODULE = 'myagent-adapt/boot';
// 以根路径脚本地址声明适配入口：开发服务器与构建都会经 resolveId 解析到虚拟入口模块。
const BOOT_URL = '/__myagent_adapt_boot__.js';

function normalizeSlash(value) {
  return value.replaceAll('\\', '/');
}

function realpathOrResolve(targetPath) {
  const resolved = path.resolve(targetPath);
  try {
    return fs.realpathSync(resolved);
  } catch {
    return resolved;
  }
}

function readJson(filePath) {
  return JSON.parse(fs.readFileSync(filePath, 'utf8'));
}

// loadAdaptPlan 读取并校验适配计划；计划缺失或版本不匹配时由调用方回退独立模板。
export function loadAdaptPlan(planPath, emit) {
  if (!planPath) return null;
  if (!fs.existsSync(planPath)) {
    emit?.({ type: 'log', level: 'warn', message: `适配计划不存在，回退独立模板: ${planPath}` });
    return null;
  }
  let plan;
  try {
    plan = readJson(planPath);
  } catch (err) {
    emit?.({ type: 'log', level: 'warn', message: `适配计划无法解析，回退独立模板: ${err.message}` });
    return null;
  }
  if (!plan || plan.schemaVersion !== SCHEMA_VERSION) {
    emit?.({ type: 'log', level: 'warn', message: '适配计划版本不匹配，回退独立模板' });
    return null;
  }
  plan.aliases = plan.aliases && typeof plan.aliases === 'object' ? plan.aliases : {};
  plan.components = Array.isArray(plan.components) ? plan.components : [];
  plan.excluded = Array.isArray(plan.excluded) ? plan.excluded : [];
  plan.styleFiles = Array.isArray(plan.styleFiles) ? plan.styleFiles : [];
  plan.themeFiles = Array.isArray(plan.themeFiles) ? plan.themeFiles : [];
  return plan;
}

function isInside(base, target) {
  if (!base || !target) return false;
  const relative = path.relative(base, target);
  return relative === '' || (!relative.startsWith('..') && !path.isAbsolute(relative));
}

// 排除清单按文件真实路径比对，防止别名、相对路径或链接绕过生产启动与认证模块。
function isExcluded(plan, resolvedId) {
  if (!resolvedId) return false;
  const cleaned = resolvedId.split('?')[0];
  const real = realpathOrResolve(cleaned);
  return plan.excluded.some(
    (entry) => entry.absPath && realpathOrResolve(entry.absPath) === real,
  );
}

// 解析目标包依赖中的模块入口，优先 exports，其次 module/main，保证与项目使用同一份依赖。
function resolvePackageEntry(packageRoot, specifier) {
  const segments = specifier.split('/');
  const pkgName = specifier.startsWith('@') ? segments.slice(0, 2).join('/') : segments[0];
  const subPath = specifier.startsWith('@') ? segments.slice(2).join('/') : segments.slice(1).join('/');
  const moduleRoot = path.join(packageRoot, 'node_modules', ...pkgName.split('/'));
  if (!fs.existsSync(moduleRoot)) return null;
  let pkgJson;
  try {
    pkgJson = readJson(path.join(moduleRoot, 'package.json'));
  } catch {
    return null;
  }
  const tryCandidate = (candidate) => {
    if (!candidate) return null;
    const full = path.join(moduleRoot, candidate);
    return fs.existsSync(full) ? realpathOrResolve(full) : null;
  };
  const exportsField = pkgJson.exports;
  if (subPath) {
    if (exportsField && typeof exportsField === 'object') {
      const hit = exportsField[`./${subPath}`];
      if (typeof hit === 'string') return tryCandidate(hit);
      if (hit && typeof hit === 'object') {
        return tryCandidate(hit.import || hit.default || hit.require || '');
      }
    }
    // 先按子路径解析 ESM 入口，避免把组件名误当成包根导致全部解析到同一文件。
    const esmDir = pkgJson.module ? path.dirname(pkgJson.module) : 'es';
    const subHit =
      tryCandidate(path.join(esmDir, `${subPath}.js`)) ||
      tryCandidate(path.join(esmDir, `${subPath}.mjs`)) ||
      tryCandidate(path.join(esmDir, subPath, 'index.js'));
    if (subHit) return subHit;
    return tryCandidate(path.join('dist', `${subPath}.js`)) || tryCandidate(subPath);
  }
  if (exportsField && typeof exportsField === 'object') {
    const root = exportsField['.'] ?? exportsField;
    if (typeof root === 'string') return tryCandidate(root);
    if (root && typeof root === 'object') {
      return tryCandidate(root.import || root.module || root.default || root.require || '');
    }
  }
  for (const field of ['module', 'main']) {
    const hit = tryCandidate(pkgJson[field]);
    if (hit) return hit;
  }
  return tryCandidate('index.js');
}

// 组件在目标包中实际可加载的入口：本地组件用真实源文件，第三方组件解析包入口。
function componentTarget(plan, component) {
  if (component.kind !== 'reuse') return '';
  if (component.package && component.package !== 'local') {
    return resolvePackageEntry(plan.packageRoot, component.package) || '';
  }
  if (!component.source || !fs.existsSync(component.source)) return '';
  const resolved = realpathOrResolve(component.source);
  if (isExcluded(plan, resolved)) return '';
  if (!isInside(realpathOrResolve(plan.packageRoot), resolved)) return '';
  return resolved;
}

// 传入组件的 children 文本，供按钮、标签等最简单展示组件直接可见。
function demoPropsFor(name) {
  return { children: name };
}

// 独立外观样式随虚拟样式模块注入，避免依赖目标项目的 CSS 变量是否定义。
const ADAPT_CSS = `
.ma-adapt-gallery {
  box-sizing: border-box;
  max-width: 1080px;
  margin: 0 auto;
  padding: 28px 20px 40px;
  color: var(--text, #eef2f8);
  background: var(--bg, #0b0e14);
  min-height: 100vh;
  font-family: var(--font-sans, 'Segoe UI', 'Microsoft YaHei UI', sans-serif);
}
.ma-adapt-gallery__title {
  margin: 0 0 18px;
  font-size: 20px;
  font-weight: 600;
}
.ma-adapt-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(280px, 1fr));
  gap: 14px;
}
.ma-adapt-item {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 14px;
  border: 1px solid var(--border, #232c3d);
  border-radius: var(--radius, 10px);
  background: var(--panel, #121722);
}
.ma-adapt-item__header {
  color: var(--dim, #98a4b8);
  font-size: 12px;
  font-family: var(--font-mono, Consolas, monospace);
}
.ma-adapt-item__preview {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  min-height: 36px;
}
.ma-adapt-item__error {
  color: var(--err, #f87171);
  font-size: 12px;
}
.ma-adapt-appearance {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 10px 12px;
  border: 1px dashed var(--border-strong, #344158);
  border-radius: var(--radius-sm, 6px);
  background: var(--raised, #1e2636);
}
.ma-adapt-appearance__title {
  font-size: 13px;
  font-weight: 600;
}
.ma-adapt-appearance__hint {
  color: var(--dim, #98a4b8);
  font-size: 12px;
}
`;

function buildPlainGalleryModule() {
  return `
const content = ${JSON.stringify(ADAPT_CSS)};
if (typeof document !== 'undefined' && !document.getElementById('myagent-adapt-style')) {
  const style = document.createElement('style');
  style.id = 'myagent-adapt-style';
  style.textContent = content;
  document.head.appendChild(style);
}
`;
}

// 主题与样式注入：样式资产缺失时仍保留基础外观样式，组件正常可见。
function buildStylesModule(styleFiles) {
  const imports = styleFiles
    .map((_file, index) => `import ${JSON.stringify(STYLE_TOKEN_PREFIX + index)};`)
    .join('\n');
  return `${imports}\nimport ${JSON.stringify(PLAIN_GALLERY_MODULE)};`;
}

function appearanceReason(component) {
  return component.reason || '组件依赖业务上下文，预览中仅展示外观占位';
}

/** 从组件模块命名空间取组件：项目本地组件全部为具名导出，第三方子路径入口取默认导出。 */
function componentExpression(entry) {
  const base = `c${entry.index}`;
  const key = JSON.stringify(entry.importedName);
  return entry.directExport
    ? `(${base}['default'] ?? ${base}[${key}] ?? ${base})`
    : `(${base}[${key}] ?? ${base})`;
}

// 画廊演示 props：按组件名给出最小可渲染参数；无参数组件不传 children，避免 input 等空元素告警。
// 返回 JS 源码字面量而非 JSON，以便 Table 等需要回调函数的组件可直接渲染。
function demoPropsExpression(name) {
  const lower = String(name).toLowerCase();
  const props = {};
  const isPrimary = /button|tag|keycap|badge|chip/.test(lower);
  props.children = isPrimary ? name : undefined;
  if (/panel|card|dialog|modal|popup|drawer/.test(lower)) {
    props.title = name;
    if (/dialog|modal|popup|drawer/.test(lower)) props.open = false;
  }
  if (/(^|-)input|field|search/.test(lower)) {
    props.label = name;
  }
  if (/listrow|list-row/.test(lower)) {
    props.name = name;
    props.index = '01';
  }
  if (/approval/.test(lower)) {
    props.tool = name;
    props.command = `${name} --demo`;
    props.summary = '预览演示命令';
  }
  if (/progress/.test(lower)) {
    props.value = 42;
    props.max = 100;
  }
  if (/table/.test(lower)) {
    return `{ columns: [{ key: 'name', title: '名称', render: (row) => row.name }], rows: [{ name: '示例行' }], rowKey: (row) => row.name }`;
  }
  if (/toaststack/.test(lower)) {
    return `{ items: [{ id: 'demo', level: 'info', title: '示例通知' }] }`;
  }
  if (/glyph|status/.test(lower)) {
    props.status = 'done';
  }
  if (/toast/.test(lower)) {
    props.item = { id: 'demo', level: 'info', title: name };
  }
  if (/agentmark/.test(lower)) {
    props.size = 28;
  }
  const clean = Object.fromEntries(Object.entries(props).filter(([, value]) => value !== undefined));
  return JSON.stringify(clean);
}

function buildAppearanceModule(plan) {
  if (plan.framework === 'vue') {
    return `
import { defineComponent, h } from 'vue';
export const AdaptedAppearance = defineComponent({
  name: 'AdaptedAppearance',
  props: { title: { type: String, default: '外观适配组件' }, hint: { type: String, default: '' } },
  setup(props) {
    return () => h('section', { class: 'ma-adapt-appearance', 'data-adapted-component': props.title }, [
      h('strong', { class: 'ma-adapt-appearance__title' }, props.title),
      h('span', { class: 'ma-adapt-appearance__hint' }, props.hint || '该组件绑定业务路由、认证或全局状态，预览中仅展示外观占位。'),
    ]);
  },
});
`;
  }
  return `
import { createElement } from 'react';
export function AdaptedAppearance({ title = '外观适配组件', hint = '' }) {
  return createElement('section', { className: 'ma-adapt-appearance', 'data-adapted-component': title },
    createElement('strong', { className: 'ma-adapt-appearance__title' }, title),
    createElement('span', { className: 'ma-adapt-appearance__hint' }, hint || '该组件绑定业务路由、认证或全局状态，预览中仅展示外观占位。'),
  );
}
`;
}

function buildGalleryModule(plan, entries, styleFiles) {
  if (plan.framework === 'vue') {
    const imports = `import ${JSON.stringify(STYLE_MODULE)};`;
    const componentImports = entries
      .filter((entry) => entry.kind === 'reuse')
      .map((entry) => `import * as c${entry.index} from ${JSON.stringify(COMPONENT_TOKEN_PREFIX + entry.index)};`)
      .join('\n');
    const usesAppearance = entries.some((entry) => entry.kind !== 'reuse');
    const items = entries
      .map((entry) => {
        if (entry.kind === 'reuse') {
          return `{ name: ${JSON.stringify(entry.name)}, component: ${componentExpression(entry)}, props: ${demoPropsExpression(entry.name)}, reason: '' }`;
        }
        return `{ name: ${JSON.stringify(entry.name)}, component: null, reason: ${JSON.stringify(entry.reason)} }`;
      })
      .join(',\n  ');
    return `
${imports}
${componentImports}
${usesAppearance ? `import { AdaptedAppearance } from ${JSON.stringify(APPEARANCE_MODULE)};` : ''}
import { defineComponent, h, onErrorCaptured, ref } from 'vue';

const ITEMS = [
  ${items}
];

const AdaptItem = defineComponent({
  name: 'AdaptItem',
  props: { item: { type: Object, required: true } },
  setup(props) {
    const failed = ref('');
    onErrorCaptured((error) => {
      failed.value = error?.message || String(error);
      return false;
    });
    return () => {
      const item = props.item;
      const body = failed.value
        ? h('span', { class: 'ma-adapt-item__error' }, '无法直接渲染：' + failed.value)
        : item.component
          ? h(item.component, item.props || {})
          : h(AdaptedAppearance, { title: item.name, hint: item.reason });
      return h('article', { class: 'ma-adapt-item', 'data-component': item.name }, [
        h('header', { class: 'ma-adapt-item__header' }, item.name),
        h('div', { class: 'ma-adapt-item__preview' }, [body]),
      ]);
    };
  },
});

export const AdaptedGallery = defineComponent({
  name: 'AdaptedGallery',
  setup() {
    return () => h('main', { class: 'ma-adapt-gallery' }, [
      h('h1', { class: 'ma-adapt-gallery__title' }, '组件适配预览'),
      h('section', { class: 'ma-adapt-grid' }, ITEMS.map((item) => h(AdaptItem, { key: item.name, item }))),
    ]);
  },
});
`;
  }
  const imports = `import ${JSON.stringify(STYLE_MODULE)};`;
  const componentImports = entries
    .filter((entry) => entry.kind === 'reuse')
    .map((entry) => `import * as c${entry.index} from ${JSON.stringify(COMPONENT_TOKEN_PREFIX + entry.index)};`)
    .join('\n');
  const usesAppearance = entries.some((entry) => entry.kind !== 'reuse');
  const items = entries
    .map((entry) => {
        if (entry.kind === 'reuse') {
          return `{ name: ${JSON.stringify(entry.name)}, component: ${componentExpression(entry)}, props: ${demoPropsExpression(entry.name)}, reason: '' }`;
      }
      return `{ name: ${JSON.stringify(entry.name)}, component: null, reason: ${JSON.stringify(entry.reason)} }`;
    })
    .join(',\n  ');
  return `
${imports}
${componentImports}
${usesAppearance ? `import { AdaptedAppearance } from ${JSON.stringify(APPEARANCE_MODULE)};` : ''}
import { Component, createElement } from 'react';

const ITEMS = [
  ${items}
];

class AdaptBoundary extends Component {
  constructor(props) {
    super(props);
    this.state = { error: '' };
  }
  static getDerivedStateFromError(error) {
    return { error: error?.message || String(error) };
  }
  render() {
    if (this.state.error) {
      return createElement('span', { className: 'ma-adapt-item__error' }, '无法直接渲染：' + this.state.error);
    }
    return this.props.children;
  }
}

export function AdaptedGallery() {
  return createElement('main', { className: 'ma-adapt-gallery' },
    createElement('h1', { className: 'ma-adapt-gallery__title' }, '组件适配预览'),
    createElement('section', { className: 'ma-adapt-grid' },
      ITEMS.map((item) => createElement(
        AdaptBoundary,
        { key: item.name },
        createElement('article', { className: 'ma-adapt-item', 'data-component': item.name },
          createElement('header', { className: 'ma-adapt-item__header' }, item.name),
          createElement('div', { className: 'ma-adapt-item__preview' },
            item.component
              ? createElement(item.component, item.props || {})
              : createElement(AdaptedAppearance, { title: item.name, hint: item.reason }),
          ),
        ),
      )),
    ),
  );
}
`;
}

function buildBootModule(plan) {
  if (plan.framework === 'vue') {
    return `
import { createApp } from 'vue';
import { AdaptedGallery } from ${JSON.stringify(GALLERY_MODULE)};
const mount = document.getElementById('app') ?? document.getElementById('root');
if (mount) {
  createApp(AdaptedGallery).mount(mount);
}
`;
  }
  return `
import { createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { AdaptedGallery } from ${JSON.stringify(GALLERY_MODULE)};
const mount = document.getElementById('root') ?? document.getElementById('app');
if (mount) {
  createRoot(mount).render(createElement(AdaptedGallery));
}
`;
}

function createAdaptPlugin(plan) {
  const aliasRules = Object.entries(plan.aliases || {})
    .map(([find, target]) => ({ find, target: realpathOrResolve(target) }))
    .sort((a, b) => b.find.length - a.find.length);

  const entries = plan.components.map((component, index) => {
    // 第三方 UI 库组件按组件名做子路径导入，避免整个包入口把所有组件解析成同一个导出。
    const target = component.package && component.package !== 'local' && component.kind === 'reuse'
      ? resolvePackageEntry(plan.packageRoot, `${component.package}/${component.name}`) ||
        resolvePackageEntry(plan.packageRoot, component.package) ||
        ''
      : componentTarget(plan, component);
    return {
      index,
      name: component.name,
      importedName: component.importedName || component.name,
      kind: target ? 'reuse' : 'appearance',
      reason: target ? '' : appearanceReason(component),
      target,
      // 第三方子路径入口直接导出的可能就是组件本身，不再按名称二次取属性。
      directExport: Boolean(component.package && component.package !== 'local' && component.kind === 'reuse' && target),
    };
  });
  const styleFiles = (plan.styleFiles || []).filter((file) => file && fs.existsSync(file));

  return [{
    name: 'myagent-adapt',
    enforce: 'pre',
    resolveId(source) {
      if (source === BOOT_URL) return VIRTUAL_PREFIX + 'boot';
      if (source === '\0myagent-adapt:boot') return VIRTUAL_PREFIX + 'boot';
      if (source === LOCAL_COMPONENT_MODULE) return VIRTUAL_PREFIX + 'components';
      if (source === APPEARANCE_MODULE) return VIRTUAL_PREFIX + 'appearance';
      if (source === STYLE_MODULE) return VIRTUAL_PREFIX + 'styles';
      if (source === GALLERY_MODULE) return VIRTUAL_PREFIX + 'gallery';
      if (source === PLAIN_GALLERY_MODULE) return VIRTUAL_PREFIX + 'plain-gallery';
      if (source === BOOT_MODULE) return VIRTUAL_PREFIX + 'boot';
      if (source.startsWith(COMPONENT_TOKEN_PREFIX)) {
        const index = Number.parseInt(source.slice(COMPONENT_TOKEN_PREFIX.length), 10);
        const entry = entries[index];
        if (!entry || !entry.target) return null;
        return entry.target;
      }
      if (source.startsWith(STYLE_TOKEN_PREFIX)) {
        const index = Number.parseInt(source.slice(STYLE_TOKEN_PREFIX.length), 10);
        if (!Number.isInteger(index) || !styleFiles[index]) return null;
        return realpathOrResolve(styleFiles[index]);
      }
      return null;
    },
    load(id) {
      if (id === VIRTUAL_PREFIX + 'styles') {
        return buildStylesModule(styleFiles);
      }
      if (id === VIRTUAL_PREFIX + 'appearance') {
        return buildAppearanceModule(plan);
      }
      if (id === VIRTUAL_PREFIX + 'components') {
        const lines = [];
        if (entries.some((entry) => entry.kind !== 'reuse')) {
          lines.push(`import { AdaptedAppearance } from ${JSON.stringify(APPEARANCE_MODULE)};`);
          lines.push(`import { createElement } from 'react';`);
        }
        for (const entry of entries) {
          if (entry.kind !== 'reuse') continue;
          const base = `c${entry.index}`;
          const key = entry.importedName || entry.name;
          lines.push(
            `import * as ${base} from ${JSON.stringify(COMPONENT_TOKEN_PREFIX + entry.index)};`,
          );
          lines.push(
            entry.directExport
              ? `export const ${entry.name} = ${base}['default'] ?? ${base}[${JSON.stringify(key)}] ?? ${base};`
              : `export const ${entry.name} = ${base}[${JSON.stringify(key)}] ?? ${base}['default'] ?? ${base};`,
          );
        }
        for (const entry of entries) {
          if (entry.kind === 'reuse') continue;
          lines.push(
            `export const ${entry.name} = (props) => createElement(AdaptedAppearance, { ...props, title: ${JSON.stringify(entry.name)}, hint: ${JSON.stringify(entry.reason)} });`,
          );
        }
        return lines.join('\n');
      }
      if (id === VIRTUAL_PREFIX + 'gallery') {
        return buildGalleryModule(plan, entries, styleFiles);
      }
      if (id === VIRTUAL_PREFIX + 'boot') {
        return buildBootModule(plan);
      }
      if (id === VIRTUAL_PREFIX + 'plain-gallery') {
        return buildPlainGalleryModule();
      }
      return null;
    },
    transformIndexHtml: {
      // pre 阶段替换原型入口脚本，让开发与构建都以适配画廊入口为准，
      // 同时不触碰 Vite 随后注入的客户端脚本。
      order: 'pre',
      handler(html) {
        let result = html;
        if (plan.defaultTheme) {
          const cleaned = result.replace(/\sdata-theme=(?:"[^"]*"|'[^']*')/, '');
          result = cleaned.replace(
            /<html\b/i,
            (match) => `${match} data-theme="${plan.defaultTheme.replace(/"/g, '')}"`,
          );
        }
        // 适配预览固定挂载组件画廊入口，移除原型模板原有入口脚本避免加载生产入口。
        const bootScript = `<script type="module" src="${BOOT_URL}"></script>`;
        const scriptPattern = /<script\b[^>]*\btype=["']module["'][^>]*>\s*<\/script>/gi;
        result = result.replace(scriptPattern, (match) => {
          if (match.includes('/@vite/client')) {
            return match;
          }
          return '';
        });
        result = result.replace(/<\/body>/i, `  ${bootScript}\n</body>`);
        return result;
      },
    },
  }];
}

export {
  createAdaptPlugin,
  LOCAL_COMPONENT_MODULE,
  STYLE_MODULE,
  APPEARANCE_MODULE,
  GALLERY_MODULE,
  PLAIN_GALLERY_MODULE,
};
