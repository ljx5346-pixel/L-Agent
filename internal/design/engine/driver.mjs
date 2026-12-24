import fs from 'node:fs';
import { createRequire } from 'node:module';
import net from 'node:net';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { parseArgs } from 'node:util';

const TAILWIND_CONFIG_NAMES = [
  'tailwind.config.cjs',
  'tailwind.config.mjs',
  'tailwind.config.js',
  'tailwind.config.ts',
];

function emit(event) {
  process.stdout.write(
    `${JSON.stringify({ ts: new Date().toISOString(), ...event })}\n`,
  );
}

function realpathOrResolve(targetPath) {
  const resolved = path.resolve(targetPath);
  try {
    return fs.realpathSync(resolved);
  } catch {
    return resolved;
  }
}

// adaptedStyleDirs 返回适配后允许 Vite 文件服务读取的外部样式目录，限定在计划样式与主题文件所在目录。
function adaptedStyleDirs(plan) {
  const dirs = [];
  for (const file of [...(plan.styleFiles || []), ...(plan.themeFiles || [])]) {
    if (file) dirs.push(path.dirname(file));
  }
  return Array.from(new Set(dirs));
}

function isBareSpecifier(source) {
  if (!source) return false;
  if (
    source.startsWith('.') ||
    source.startsWith('/') ||
    source.startsWith('\\') ||
    source.startsWith('\0') ||
    source.startsWith('virtual:') ||
    source.startsWith('node:') ||
    source.startsWith('http://') ||
    source.startsWith('https://') ||
    source.startsWith('data:')
  ) {
    return false;
  }
  // 排除 Windows 盘符绝对路径（如 C:\... 或 C:/...）
  if (/^[a-zA-Z]:[\\/]/.test(source)) {
    return false;
  }
  return true;
}

function formatError(err, phase = 'runtime') {
  if (!err) {
    return { type: 'error', phase, message: '未知错误' };
  }
  if (typeof err === 'string') {
    return { type: 'error', phase, message: err };
  }
  const loc = err.loc && typeof err.loc === 'object' ? err.loc : undefined;
  const file = err.id || loc?.file || undefined;
  return {
    type: 'error',
    phase,
    code: typeof err.code === 'string' ? err.code : undefined,
    message: err.message || String(err),
    file,
    line: typeof loc?.line === 'number' ? loc.line : undefined,
    column: typeof loc?.column === 'number' ? loc.column : undefined,
    frame: typeof err.frame === 'string' ? err.frame : undefined,
  };
}

const VUE_COMPILER_PACKAGE = '@vue/compiler-sfc';

// 编译器与运行库必须同为锁定版本，SFC 编译产物跨小版本混用会在运行时出现无法定位的渲染异常。
function readEnvVersion(envRoot, pkgName) {
  try {
    const raw = fs.readFileSync(path.join(envRoot, 'node_modules', pkgName, 'package.json'), 'utf8');
    return JSON.parse(raw).version ?? '';
  } catch {
    return '';
  }
}

function detectFramework(draftRoot) {
  // 入口脚本无法区分框架（HTML 模板同样使用 src/main.js），以单文件组件是否存在作为判据。
  const vueCandidates = ['src/App.vue', 'App.vue'];
  for (const rel of vueCandidates) {
    if (fs.existsSync(path.join(draftRoot, rel))) {
      return 'vue';
    }
  }
  const reactCandidates = [
    'src/main.tsx',
    'src/main.jsx',
    'src/App.tsx',
    'src/App.jsx',
    'main.tsx',
    'main.jsx',
  ];
  for (const rel of reactCandidates) {
    if (fs.existsSync(path.join(draftRoot, rel))) {
      return 'react';
    }
  }
  return 'html';
}

function hasTailwindDirective(dir, depth = 0) {
  if (depth > 3 || !fs.existsSync(dir)) return false;
  let entries;
  try {
    entries = fs.readdirSync(dir, { withFileTypes: true });
  } catch {
    return false;
  }
  for (const entry of entries) {
    if (entry.name === 'node_modules' || entry.name === 'dist' || entry.name === '.history') {
      continue;
    }
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      if (hasTailwindDirective(full, depth + 1)) return true;
    } else if (/\.(css|scss)$/i.test(entry.name)) {
      try {
        const content = fs.readFileSync(full, 'utf8');
        if (/@tailwind\b/.test(content)) return true;
      } catch {
        // 忽略不可读文件
      }
    }
  }
  return false;
}

function findTailwindConfig(draftRoot) {
  for (const name of TAILWIND_CONFIG_NAMES) {
    const candidate = path.join(draftRoot, name);
    if (fs.existsSync(candidate)) {
      return candidate;
    }
  }
  return null;
}

async function importFromEnv(envRequire, pkgPath) {
  const resolved = envRequire.resolve(pkgPath);
  return import(pathToFileURL(resolved).href);
}

function getFreePort(host) {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, host, () => {
      const addr = srv.address();
      const port = addr && typeof addr === 'object' ? addr.port : 0;
      srv.close((err) => (err ? reject(err) : resolve(port)));
    });
  });
}

function buildEnvAliases(draftRoot, envRoot, envRequire) {
  const aliases = {};
  let envPkg;
  try {
    envPkg = JSON.parse(fs.readFileSync(path.join(envRoot, 'package.json'), 'utf8'));
  } catch {
    return aliases;
  }
  const deps = Object.keys({
    ...(envPkg.dependencies || {}),
    ...(envPkg.devDependencies || {}),
  });
  const draftRequire = createRequire(path.join(draftRoot, 'package.json'));
  for (const pkgName of deps) {
    if (pkgName.startsWith('@types/')) continue;
    // Vite 自身作为构建驱动从环境路径加载，不能别名为目录，否则其内部虚拟模块（如
    // vite/modulepreload-polyfill）会被改写成本不存在的子路径。
    if (pkgName === 'vite') continue;
    try {
      // 若稿件自身或宿主项目已提供该依赖，则优先保留本地解析，支持 S07 项目适配覆盖。
      draftRequire.resolve(`${pkgName}/package.json`);
      continue;
    } catch {
      // 稿件侧未提供，则回落到环境路径中的锁定包。
    }
    try {
      aliases[pkgName] = path.dirname(envRequire.resolve(`${pkgName}/package.json`));
    } catch {
      // 忽略无 package.json 导出的包
    }
  }
  return aliases;
}

// 框架插件注册表：S05（Vue）与 S07（适配层）可在此直接注册新框架适配器。
const FRAMEWORK_ADAPTERS = {
  async react({ envRequire }) {
    const mod = await importFromEnv(envRequire, '@vitejs/plugin-react');
    const reactPlugin = mod.default ?? mod;
    return [reactPlugin()];
  },
  async vue({ envRoot, envRequire }) {
    const runtimeVersion = readEnvVersion(envRoot, 'vue');
    const compilerVersion = readEnvVersion(envRoot, VUE_COMPILER_PACKAGE);
    if (!compilerVersion) {
      throw new Error(`环境路径缺少 Vue 编译器: ${VUE_COMPILER_PACKAGE}`);
    }
    if (runtimeVersion !== compilerVersion) {
      throw new Error(
        `Vue 运行库 ${runtimeVersion || '缺失'} 与编译器 ${compilerVersion} 版本不一致，需保持锁定同版本`,
      );
    }
    const mod = await importFromEnv(envRequire, '@vitejs/plugin-vue');
    const vuePlugin = mod.default ?? mod;
    // 编译器实例显式取自环境锁定版本，避免插件自带解析结果落到其他小版本。
    const compiler = await importFromEnv(envRequire, VUE_COMPILER_PACKAGE);
    return [vuePlugin({ compiler })];
  },
  async html() {
    return [];
  },
};

function createEnvResolvePlugin(envRoot, envRequire) {
  const envImporter = path.join(envRoot, 'package.json');
  return {
    name: 'myagent-env-resolve',
    async resolveId(source, importer, options) {
      if (!isBareSpecifier(source)) {
        return null;
      }
      // Vite 自身的虚拟模块（vite/modulepreload-polyfill 等）交由 Vite 内置插件解析，
      // 不能被本地或环境目录按文件路径兜底，否则会指向不存在的子路径。
      if (source === 'vite' || source.startsWith('vite/')) {
        return null;
      }
      if (importer && !importer.startsWith(envRoot)) {
        const local = await this.resolve(source, importer, {
          ...options,
          skipSelf: true,
        });
        if (local) return local;
      }
      const fromEnv = await this.resolve(source, envImporter, {
        ...options,
        skipSelf: true,
      });
      if (fromEnv) return fromEnv;
      try {
        return envRequire.resolve(source);
      } catch {
        return null;
      }
    },
  };
}

function createOfflineExportPlugin(enabled) {
  return {
    name: 'myagent-offline-export',
    apply: 'build',
    transformIndexHtml: {
      order: 'post',
      handler(html) {
        if (!enabled) return html;
        return html
          .replace(/\s+crossorigin(?:="[^"]*")?/gi, '')
          .replace(
            /<script\b([^>]*?)\btype=["']module["']([^>]*?\bsrc=["'][^"']+["'][^>]*)>/gi,
            (_match, before, after) =>
              `<script defer${before}${after}>`.replace(/\s{2,}/g, ' '),
          );
      },
    },
  };
}

function buildContentSecurityPolicy({ isDev, allowedOrigins }) {
  const ancestors = ["'self'", ...allowedOrigins].join(' ');
  const scriptSrc = isDev ? "'self' 'unsafe-inline'" : "'self'";
  const styleSrc = "'self' 'unsafe-inline'";
  const connectSrc = isDev
    ? "'self' ws://127.0.0.1:* http://127.0.0.1:*"
    : "'self'";
  return [
    "default-src 'self'",
    `script-src ${scriptSrc}`,
    `style-src ${styleSrc}`,
    "img-src 'self' data: blob:",
    "font-src 'self' data:",
    `connect-src ${connectSrc}`,
    "object-src 'none'",
    "base-uri 'self'",
    `frame-ancestors ${ancestors}`,
  ].join('; ');
}

function createPreviewSecurityPlugin({ allowedOrigins, onErrorStateChange, getReadyUrl }) {
  return {
    name: 'myagent-preview-security',
    configureServer(server) {
      const csp = buildContentSecurityPolicy({ isDev: true, allowedOrigins });

      server.middlewares.use((_req, res, next) => {
        res.removeHeader('X-Powered-By');
        res.removeHeader('Server');
        res.setHeader('X-Content-Type-Options', 'nosniff');
        res.setHeader('Referrer-Policy', 'strict-origin-when-cross-origin');
        res.setHeader('Permissions-Policy', 'camera=(), microphone=(), geolocation=()');
        res.setHeader('Content-Security-Policy', csp);
        if (allowedOrigins.length === 0) {
          res.setHeader('X-Frame-Options', 'SAMEORIGIN');
        }
        next();
      });

      const originalSend = server.ws.send.bind(server.ws);
      server.ws.send = (payload, ...rest) => {
        if (payload && typeof payload === 'object') {
          if (payload.type === 'error') {
            onErrorStateChange(true);
            emit(formatError(payload.err, 'transform'));
          } else if (payload.type === 'update' || payload.type === 'full-reload') {
            const files = Array.isArray(payload.updates)
              ? payload.updates.map((u) => u.path).filter(Boolean)
              : [];
            emit({
              type: 'hmr',
              event: payload.type,
              files,
            });
            if (onErrorStateChange(false)) {
              emit({
                type: 'recovered',
                url: getReadyUrl(),
              });
            }
          }
        }
        return originalSend(payload, ...rest);
      };
    },
  };
}

async function resolvePostcssConfig({ tailwindMode, draftRoot, envRequire }) {
  if (tailwindMode === 'off') {
    return undefined;
  }
  const configPath = findTailwindConfig(draftRoot);
  const shouldEnable =
    tailwindMode === 'on' ||
    Boolean(configPath) ||
    hasTailwindDirective(path.join(draftRoot, 'src')) ||
    hasTailwindDirective(draftRoot);

  if (!shouldEnable) {
    return undefined;
  }

  const tailwindMod = await importFromEnv(envRequire, 'tailwindcss');
  const autoprefixerMod = await importFromEnv(envRequire, 'autoprefixer');
  const tailwindcss = tailwindMod.default ?? tailwindMod;
  const autoprefixer = autoprefixerMod.default ?? autoprefixerMod;

  const tailwindInput = configPath
    ? configPath
    : {
        content: [
          path.join(draftRoot, 'index.html'),
          path.join(draftRoot, 'src/**/*.{js,ts,jsx,tsx,html}'),
        ],
      };

  return {
    plugins: [tailwindcss(tailwindInput), autoprefixer()],
  };
}

function createStructuredLogger() {
  return {
    hasWarned: false,
    info(msg) {
      if (msg && msg.trim()) {
        emit({ type: 'log', level: 'info', message: msg.trim() });
      }
    },
    warn(msg) {
      this.hasWarned = true;
      if (msg && msg.trim()) {
        emit({ type: 'log', level: 'warn', message: msg.trim() });
      }
    },
    warnOnce(msg) {
      this.warn(msg);
    },
    error(msg, options) {
      const err = options?.error ?? msg;
      emit(formatError(err, 'runtime'));
    },
    clearScreen() {},
    hasErrorLogged() {
      return false;
    },
  };
}

function parseCliArgs() {
  const { values, positionals } = parseArgs({
    args: process.argv.slice(2),
    allowPositionals: true,
    options: {
      mode: { type: 'string' },
      root: { type: 'string' },
      env: { type: 'string' },
      framework: { type: 'string', default: 'auto' },
      host: { type: 'string', default: '127.0.0.1' },
      port: { type: 'string', default: '0' },
      out: { type: 'string' },
      base: { type: 'string', default: './' },
      offline: { type: 'boolean', default: true },
      'no-offline': { type: 'boolean', default: false },
      sourcemap: { type: 'boolean', default: false },
      tailwind: { type: 'string', default: 'auto' },
      allow: { type: 'string', multiple: true, default: [] },
      'allowed-origin': { type: 'string', multiple: true, default: [] },
      'watch-stdin': { type: 'boolean', default: false },
      adapt: { type: 'string' },
    },
  });

  const mode = values.mode || positionals[0] || 'dev';
  if (mode !== 'dev' && mode !== 'build') {
    throw new Error(`不支持的运行模式: ${mode}（仅支持 dev / build）`);
  }

  const driverDir = path.dirname(fileURLToPath(import.meta.url));
  const draftRoot = realpathOrResolve(values.root || process.cwd());
  const envRoot = realpathOrResolve(values.env || driverDir);
  const port = Number.parseInt(values.port, 10);
  if (Number.isNaN(port) || port < 0 || port > 65535) {
    throw new Error(`无效端口号: ${values.port}`);
  }

  const offline = values['no-offline'] ? false : Boolean(values.offline);
  const outDir = values.out
    ? path.resolve(draftRoot, values.out)
    : path.join(draftRoot, 'dist');

  return {
    mode,
    draftRoot,
    envRoot,
    framework: values.framework,
    host: values.host,
    port,
    outDir,
    base: values.base,
    offline,
    sourcemap: Boolean(values.sourcemap),
    tailwindMode: values.tailwind,
    extraAllowDirs: values.allow.map((dir) => realpathOrResolve(dir)),
    allowedOrigins: values['allowed-origin'].filter(Boolean),
    watchStdin: Boolean(values['watch-stdin']),
    adaptPlanPath: values.adapt ? realpathOrResolve(values.adapt) : '',
  };
}

function collectOutputFiles(outDir, baseDir = outDir) {
  if (!fs.existsSync(baseDir)) return [];
  const files = [];
  for (const entry of fs.readdirSync(baseDir, { withFileTypes: true })) {
    const full = path.join(baseDir, entry.name);
    if (entry.isDirectory()) {
      files.push(...collectOutputFiles(outDir, full));
    } else {
      files.push(path.relative(outDir, full).replaceAll('\\', '/'));
    }
  }
  return files;
}

async function run() {
  const opts = parseCliArgs();

  if (!fs.existsSync(opts.draftRoot)) {
    throw new Error(`稿件根目录不存在: ${opts.draftRoot}`);
  }
  const entryHtml = path.join(opts.draftRoot, 'index.html');
  if (!fs.existsSync(entryHtml)) {
    throw new Error(`稿件缺少入口 index.html: ${entryHtml}`);
  }

  const envPkgJson = path.join(opts.envRoot, 'package.json');
  if (!fs.existsSync(envPkgJson)) {
    throw new Error(`环境路径缺少 package.json: ${envPkgJson}`);
  }
  const envRequire = createRequire(envPkgJson);
  const vite = await importFromEnv(envRequire, 'vite');

  const framework =
    opts.framework === 'auto' ? detectFramework(opts.draftRoot) : opts.framework;
  const adapter = FRAMEWORK_ADAPTERS[framework];
  if (!adapter) {
    throw new Error(`未注册的原型框架: ${framework}`);
  }

  const frameworkPlugins = await adapter({
    draftRoot: opts.draftRoot,
    envRoot: opts.envRoot,
    envRequire,
    mode: opts.mode,
  });

  const postcssConfig = await resolvePostcssConfig({
    tailwindMode: opts.tailwindMode,
    draftRoot: opts.draftRoot,
    envRequire,
  });

  const envNodeModules = realpathOrResolve(path.join(opts.envRoot, 'node_modules'));
  const fsAllow = Array.from(
    new Set([opts.draftRoot, envNodeModules, ...opts.extraAllowDirs]),
  );
  const envAliases = buildEnvAliases(opts.draftRoot, opts.envRoot, envRequire);

  // 项目适配计划由 Go 侧只读检测后写入，驱动只消费其中的别名、样式与组件映射，不执行计划附带的代码。
  // 适配插件按需动态加载：未带适配计划时保持独立模板路径，不受适配文件是否随运行包释放影响。
  let adaptPlan = null;
  let adaptPlugins = [];
  if (opts.adaptPlanPath) {
    try {
      const adaptModule = await import(new URL('./adapt/index.mjs', import.meta.url).href);
      adaptPlan = adaptModule.loadAdaptPlan(opts.adaptPlanPath, emit);
      if (adaptPlan) {
        adaptPlugins = adaptModule.createAdaptPlugin(adaptPlan);
      }
    } catch (err) {
      emit({
        type: 'log',
        level: 'warn',
        message: `适配插件不可用，回退独立模板: ${err.message}`,
      });
      adaptPlan = null;
    }
  }
  // 适配时项目别名优先于模板环境别名，且框架与组件必须解析到项目依赖中的同一实例。
  const adaptedAliases = adaptPlan ? { ...envAliases, ...adaptPlan.aliases } : envAliases;
  const adaptedFsAllow = adaptPlan && adaptPlan.packageRoot
    ? Array.from(new Set([...fsAllow, realpathOrResolve(adaptPlan.packageRoot), ...adaptedStyleDirs(adaptPlan)]))
    : fsAllow;

  let hasActiveError = false;
  let readyUrl = '';
  const onErrorStateChange = (nextHasError) => {
    const wasError = hasActiveError;
    hasActiveError = Boolean(nextHasError);
    return wasError && !hasActiveError;
  };

  const sharedConfig = {
    root: opts.draftRoot,
    base: opts.mode === 'build' ? opts.base : '/',
    configFile: false,
    clearScreen: false,
    customLogger: createStructuredLogger(),
    plugins: [
      ...frameworkPlugins,
      ...adaptPlugins,
      createEnvResolvePlugin(opts.envRoot, envRequire),
      createPreviewSecurityPlugin({
        allowedOrigins: opts.allowedOrigins,
        onErrorStateChange,
        getReadyUrl: () => readyUrl,
      }),
      createOfflineExportPlugin(opts.offline),
    ],
    resolve: {
      alias: adaptedAliases,
    },
    optimizeDeps: {
      esbuildOptions: {
        nodePaths: [envNodeModules],
      },
    },
    css: {
      preprocessorOptions: {
        scss: {
          api: 'modern-compiler',
        },
      },
      ...(postcssConfig ? { postcss: postcssConfig } : {}),
    },
  };

  if (opts.mode === 'build') {
    const startedAt = Date.now();
    emit({
      type: 'build_start',
      mode: 'build',
      framework,
      root: opts.draftRoot,
      outDir: opts.outDir,
    });

    await vite.build({
      ...sharedConfig,
      build: {
        outDir: opts.outDir,
        emptyOutDir: true,
        sourcemap: opts.sourcemap,
        rollupOptions: opts.offline
          ? {
              output: {
                format: 'iife',
                inlineDynamicImports: true,
              },
            }
          : undefined,
      },
    });

    emit({
      type: 'build_success',
      mode: 'build',
      framework,
      root: opts.draftRoot,
      outDir: opts.outDir,
      durationMs: Date.now() - startedAt,
      files: collectOutputFiles(opts.outDir),
    });
    return;
  }

  const corsOrigin =
    opts.allowedOrigins.length > 0 ? opts.allowedOrigins : false;
  const listenPort = opts.port === 0 ? await getFreePort(opts.host) : opts.port;

  const server = await vite.createServer({
    ...sharedConfig,
    server: {
      host: opts.host,
      port: listenPort,
      strictPort: true,
      cors: corsOrigin ? { origin: corsOrigin } : false,
      fs: {
        strict: true,
        allow: adaptedFsAllow,
      },
    },
  });

  await server.listen();
  const address = server.httpServer?.address();
  const actualPort =
    address && typeof address === 'object' ? address.port : opts.port;
  readyUrl = `http://${opts.host}:${actualPort}/`;

  emit({
    type: 'ready',
    mode: 'dev',
    url: readyUrl,
    host: opts.host,
    port: actualPort,
    framework,
    root: opts.draftRoot,
    adapted: Boolean(adaptPlan),
  });

  let shuttingDown = false;
  const shutdown = async (reason) => {
    if (shuttingDown) return;
    shuttingDown = true;
    try {
      await server.close();
    } finally {
      emit({ type: 'exit', exitCode: 0, reason });
      process.exit(0);
    }
  };

  process.on('SIGINT', () => void shutdown('sigint'));
  process.on('SIGTERM', () => void shutdown('sigterm'));
  if (opts.watchStdin) {
    process.stdin.resume();
    process.stdin.on('end', () => void shutdown('stdin_closed'));
    process.stdin.on('close', () => void shutdown('stdin_closed'));
  }
}

run().catch((err) => {
  emit(formatError(err, 'startup'));
  emit({ type: 'exit', exitCode: 1, reason: 'error' });
  process.exit(1);
});
