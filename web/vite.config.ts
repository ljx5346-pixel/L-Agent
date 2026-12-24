import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// 默认输出到 web/dist，由构建脚本按需同步至桌面宿主内嵌目录。
export default defineConfig({
  plugins: [react()],
  server: {
    host: '127.0.0.1',
    port: 5173,
    strictPort: true,
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
  },
});
