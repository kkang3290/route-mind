import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'

export default defineConfig({
 base: '/admin/',
 plugins: [react()],
 build: { outDir: '../internal/webui/dist', emptyOutDir: true, sourcemap: false,
   rolldownOptions: {
     output: { codeSplitting: { groups: [{ name: 'chart-renderer', test: /node_modules[\\/]zrender[\\/]/ }] } },
   },
 },
 server: { proxy: { '/admin/api': { target: 'http://127.0.0.1:8080', changeOrigin: false } } },
 test: { maxWorkers: 2, environment: 'jsdom', setupFiles: ['./src/test/setup.ts'], include: ['src/**/*.test.{ts,tsx}'], restoreMocks: true },
})
