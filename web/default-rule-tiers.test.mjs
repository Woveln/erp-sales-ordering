import test from 'node:test'
import assert from 'node:assert/strict'
import { build } from 'esbuild'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'

async function loadDefaultRuleTierFlow() {
  const directory = await mkdtemp(join(tmpdir(), 'default-gift-tier-'))
  const output = join(directory, 'bundle.mjs')
  await build({ entryPoints: [new URL('./src/default-rule-tiers.js', import.meta.url).pathname], outfile: output,
    bundle: true, format: 'esm', platform: 'node' })
  return { module: await import(pathToFileURL(output).href), cleanup: () => rm(directory, { recursive: true, force: true }) }
}

test('default gift single-segment type survives form editing, mock API round-trip, save and list echo', async () => {
  const { module: flow, cleanup } = await loadDefaultRuleTierFlow()
  try {
    for (const business_type of ['促销', '样品']) {
      const edited = { buy_quantity: '10', gift_product_id: '3', label: '单段', repeat: false, max_uses: '',
        split: [{ quantity: '2', business_type }] }
      const request = { scope: 'all', product_id: 8, no_auto_gift: false, enabled: true,
        tiers: [flow.defaultGiftTierPayload(edited)] }
      assert.deepEqual(request.tiers[0].split, [{ quantity: 2, business_type }])
      assert.equal(request.tiers[0].gift_quantity, 2)

      let saved
      const api = async (path, body) => {
        assert.equal(path, '/admin/gift-rules')
        saved = structuredClone(body)
        return structuredClone(body)
      }
      const saveResponse = await api('/admin/gift-rules', request)
      assert.equal(saveResponse.tiers[0].split[0].business_type, business_type)
      const listedRules = [structuredClone(saveResponse)]
      const listedTier = listedRules.find(rule => rule.product_id === 8).tiers[0]
      const reopened = flow.defaultGiftTierForm(listedTier)
      assert.deepEqual(reopened.split, [{ quantity: '2', business_type }])
      assert.equal(saved.tiers[0].split[0].business_type, business_type)
    }
  } finally {
    await cleanup()
  }
})
