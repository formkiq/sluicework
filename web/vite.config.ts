import { defineConfig } from 'vite'

export default defineConfig({
  server: { proxy: { '/api': 'http://127.0.0.1:7443' } },
  build: {
    sourcemap: false,
    rollupOptions: { input: { main: 'index.html', status: 'status.html' } },
  },
})
