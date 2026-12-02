import { build } from 'esbuild'
import { copyFile, mkdir } from 'node:fs/promises'

await mkdir('dist', { recursive: true })
await build({
  entryPoints: ['src/main.jsx'],
  bundle: true,
  jsx: 'automatic',
  minify: true,
  outfile: 'dist/main.js',
})
await copyFile('index.html', 'dist/index.html')
