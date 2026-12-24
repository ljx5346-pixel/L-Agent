import { defineConfig, type Plugin } from 'vite';
import react from '@vitejs/plugin-react';

// 将 ESM 入口脚本改写为传统延迟脚本，确保静态导出通过 file:// 离线打开时无 CORS 拦截。
function offlineExportPlugin(): Plugin {
  return {
    name: 'myagent-offline-export',
    apply: 'build',
    transformIndexHtml: {
      order: 'post',
      handler(html) {
        return html
          .replace(/\s+crossorigin(?:="[^"]*")?/gi, '')
          .replace(
            /<script\b([^>]*?)\btype=["']module["']([^>]*?\bsrc=["'][^"']+["'][^>]*)>/gi,
            (_match, before: string, after: string) =>
              `<script defer${before}${after}>`.replace(/\s{2,}/g, ' '),
          );
      },
    },
  };
}

export default defineConfig({
  base: './',
  plugins: [react(), offlineExportPlugin()],
  server: {
    host: '127.0.0.1',
    port: 5174,
    strictPort: true,
    fs: {
      strict: true,
    },
  },
  css: {
    preprocessorOptions: {
      scss: {
        api: 'modern-compiler',
      },
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
    rollupOptions: {
      output: {
        format: 'iife',
        inlineDynamicImports: true,
      },
    },
  },
});
