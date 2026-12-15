import { createServer, request } from 'node:http'
import { paths } from '../../mock/zhibang.mjs'

function decode(value) {
  const encoded = value.slice(16).replace('mss2gdhb', '==').replace('mssgdhb', '=')
  return Buffer.from(encoded.replace(/(.)(.)/g, '$2$1'), 'base64').toString()
}

function form(text) {
  const pairs = new URLSearchParams(text)
  const encoded = pairs.get('__zbservices_endata')
  const fields = encoded ? Object.fromEntries(encoded.split('\x01').filter(Boolean).map(pair => pair.split('\x02').map(decode))) : Object.fromEntries(pairs)
  if (fields.__billsavetimestamp) fields.__billsavetimestamp = '<save>'
  if (fields.b_f_sv_contractlist) {
    const [header, ...rows] = fields.b_f_sv_contractlist.split('\x02\x04')
    const names = header.split('\x01\x03')
    fields.b_f_sv_contractlist = rows.filter(Boolean).map(row => {
      const values = row.split('\x01\x03')
      return Object.fromEntries(names.map((name, index) => [name, values[index]]))
    })
  }
  return fields
}

function parse(text) {
  if (/^\s*[{[]/.test(text)) return JSON.parse(text)
  return text.replace(/"savetimestamp":"[^"]+"/g, '"savetimestamp":"<save>"')
}

export async function recorder(stack, layer, target) {
  const server = createServer(async (incoming, outgoing) => {
    let event
    try {
      const chunks = []
      for await (const chunk of incoming) chunks.push(chunk)
      const bytes = Buffer.concat(chunks)
      const path = incoming.url.split('?')[0]
      const track = layer === 'mock' ? [paths.contractList, paths.contractDetail, paths.contractAdd, paths.contractModify].includes(path)
        : /contract|\/fields\//i.test(path)
      if (track) {
        const body = incoming.headers['content-type']?.includes('urlencoded') ? form(bytes.toString()) : parse(bytes.toString())
        event = { layer, method: incoming.method, path: incoming.url, body }
        stack.events.push(event)
      }
      const upstream = request(target + incoming.url, {
        method: incoming.method, headers: { ...incoming.headers, host: new URL(target).host }, signal: stack.signal,
      }, async response => {
        try {
          const data = []
          for await (const chunk of response) data.push(chunk)
          const buffer = Buffer.concat(data)
          if (event) Object.assign(event, { status: response.statusCode, response: parse(buffer.toString()) })
          outgoing.writeHead(response.statusCode, response.headers)
          outgoing.end(buffer)
        } catch (error) { stack.recordError = error; outgoing.destroy() }
      })
      upstream.on('error', error => {
        if (event && error.code === 'ECONNRESET' && path === paths.contractAdd) event.disconnected = true
        else stack.recordError = error
        outgoing.destroy()
      })
      upstream.end(bytes)
    } catch (error) { stack.recordError = error; outgoing.destroy() }
  })
  await new Promise((accept, reject) => server.once('error', reject).listen(0, '127.0.0.1', accept))
  stack.resources.push(() => new Promise(accept => { server.close(accept); server.closeAllConnections() }))
  return `http://127.0.0.1:${server.address().port}`
}
