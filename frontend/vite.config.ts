import { defineConfig, searchForWorkspaceRoot } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'
import { readFileSync } from 'fs'

const pkg = JSON.parse(readFileSync(path.resolve(__dirname, 'package.json'), 'utf-8'))

// Home of build/appicon.svg, which the app shell imports as the canonical
// app mark. Vite's dev server serves only paths inside server.fs.allow;
// the default (searchForWorkspaceRoot) stops at frontend/, so the icon's
// directory is appended explicitly — the repo root itself stays out.
// Production builds are unaffected (rollup reads the file from disk).
const appAssetsRoot = path.resolve(__dirname, '../build')

export default defineConfig({
  base: './',
  plugins: [react(), tailwindcss()],
  // The Rust/WASM office-document viewer ships its parser .wasm next to its
  // JS and references both with `new URL(…, import.meta.url)`. The dev-server
  // dependency optimizer rewrites that URL into its own cache path and the
  // WASM load fails (the bug the library documents for Vite 7; Vite 6's
  // optimizer has the same class of problem — fixed only in Vite 8). Excluded
  // packages are served from node_modules as-is, keeping the reference
  // intact. The OpenDocument add-on uses the identical asset-reference form,
  // so it needs the same exclusion. Production builds are unaffected.
  optimizeDeps: {
    exclude: ['@silurus/ooxml', '@silurus/ooxml-opendocument'],
  },
  define: {
    __APP_VERSION__: JSON.stringify(pkg.version),
  },
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
  server: {
    fs: {
      allow: [searchForWorkspaceRoot(__dirname), appAssetsRoot],
    },
  },
})
