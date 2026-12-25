import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// The dev server and the preview listen on this machine only, as mangest
// does, and hand /api to a mangest started with its default --listen.
const mangest = 'http://127.0.0.1:8080'

export default defineConfig({
  plugins: [react()],
  server: { host: '127.0.0.1', proxy: { '/api': mangest } },
  preview: { host: '127.0.0.1', proxy: { '/api': mangest } },
  build: {
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [{ name: 'vendor', test: /node_modules/ }],
        },
      },
    },
  },
})
