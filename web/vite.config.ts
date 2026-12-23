import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

export default defineConfig(({ mode }) => ({
  plugins: [react(), {
    name: 'title',
    transformIndexHtml: (html: string) => html.replace('%APP_TITLE%</title>', mode === 'demo'
      ? 'Trunkline demo</title>\n    <meta name="description" content="Click-through demo of Trunkline, a self-hosted monitoring tool for Asterisk call centers, filled with made-up sample calls. Shows live calls, ASR, ACD, queues, phones, server load, alerts, call search and SIP call traces in the style of Homer. Dark sidebar, white panels, blue and orange charts." />'
      : 'Trunkline</title>'),
  }],
  base: mode === 'demo' ? './' : '/',
  build: { assetsInlineLimit: 0 },
  define: mode === 'demo' ? { 'import.meta.env.MODE': '"demo"' } : undefined,
  server: { proxy: { '/api': 'http://127.0.0.1:8080' } },
}))
