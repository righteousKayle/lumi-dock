import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'
import tailwindcss from '@tailwindcss/vite'

export default defineConfig({
  plugins: [vue(), tailwindcss()],
  server: {
    port: 5173,
    proxy: {
      '/api': {
        target: process.env.VITE_HUB_PROXY || 'http://127.0.0.1:8443',
        changeOrigin: true,
        secure: false,
      },
      '/ca.crt': {
        target: process.env.VITE_HUB_PROXY || 'http://127.0.0.1:8443',
        changeOrigin: true,
        secure: false,
      },
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
  },
})
