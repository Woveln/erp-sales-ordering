import test from 'node:test'
import assert from 'node:assert/strict'
import { build } from 'esbuild'
import { mkdtemp, readFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'

test('default gift tier payload preserves a single selected business type', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'default-gift-tier-'))
  try {
    const output = join(directory, 'bundle.mjs')
    await build({ entryPoints: [new URL('./src/default-rule-tiers.js', import.meta.url).pathname], outfile: output, bundle: true, format: 'esm', platform: 'node' })
    const module = await import(pathToFileURL(output).href)
    for (const business_type of ['赠送', '促销', '样品']) {
      const payload = module.defaultGiftTierPayload({ buy_quantity: '10', gift_product_id: '3', label: '单段', repeat: false, max_uses: '', split: [{ quantity: '2', business_type }] })
      assert.equal(payload.gift_quantity, 2)
      assert.deepEqual(payload.split, [{ quantity: 2, business_type }])
    }
  } finally {
    await rm(directory, { recursive: true, force: true })
  }
})
