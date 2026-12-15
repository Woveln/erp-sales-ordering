import { appendFileSync } from 'node:fs'
import { Stack } from './stack.mjs'
import { Client } from './client.mjs'

const raw = Client.prototype.raw
Client.prototype.raw = async function (...args) {
  const result = await raw.apply(this, args)
  if (process.env.PARITY_STEP === this.step && this.stack.dir.endsWith(process.env.PARITY_SIDE)) {
    appendFileSync(process.env.PARITY_TRACE, JSON.stringify([this.step, result.status]) + '\n')
    result.status = Number(process.env.PARITY_STATUS)
  }
  return result
}

const start = Stack.prototype.start
Stack.prototype.start = async function (name, ...args) {
  const url = await start.call(this, name, ...args)
  if (process.env.PARITY_FAULT) appendFileSync(process.env.PARITY_TRACE, JSON.stringify({ dir: this.dir, ...this.processes.at(-1) }) + '\n')
  if (name === 'bridge' && this.dir.endsWith('B')) {
    switch (process.env.PARITY_FAULT) {
      case 'interrupt': throw new Error('B startup interrupted')
      case 'signal': process.kill(process.pid, 'SIGTERM'); break
      case 'timeout': await new Promise((accept, reject) => this.signal.addEventListener('abort', () => reject(this.signal.reason), { once: true }))
    }
  }
  return url
}

if (process.env.PARITY_FAULT === 'timeout') {
  const schedule = globalThis.setTimeout
  globalThis.setTimeout = (callback, duration, ...args) => schedule(callback, duration === 120000 ? 8000 : duration, ...args)
}
