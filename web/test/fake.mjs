// A server between the browser and the demo: it can change any answer and cut the
// event stream, to produce what a healthy simulated machine never shows.
import http from 'node:http'

const demo = process.env.DEMO ?? 'http://127.0.0.1:8650'

/** An answer with a status other than 200. */
export class Reply {
  constructor(status, body) {
    this.status = status
    this.body = body
  }
}

export class Fake {
  /** 'GET state' → (what the demo says, request body) => answer. A change that is not here never reaches the demo. */
  answers = {}
  /** Every request to the API: {method, path, body, token}. */
  seen = []
  #streams = new Set()
  #down = false

  static async start() {
    const f = new Fake()
    f.server = http.createServer((q, r) => f.#handle(q, r).catch((e) => (console.error(e), r.destroy())))
    await new Promise((ok) => f.server.listen(0, '127.0.0.1', ok))
    f.url = `http://127.0.0.1:${f.server.address().port}`
    f.state = await f.demo('state')
    f.answers['GET state'] = () => f.state
    return f
  }

  demo = async (path) => (await fetch(`${demo}/api/${path}`)).json()

  async #handle(q, r) {
    const { pathname: path, search } = new URL(q.url, this.url)
    if (!path.startsWith('/api/')) {
      const x = await fetch(demo + path + search)
      r.writeHead(x.status, { 'Content-Type': x.headers.get('content-type') ?? '' })
      return r.end(Buffer.from(await x.arrayBuffer()))
    }
    const name = path.slice(5)
    if (name === 'events') {
      if (this.#down) return q.destroy()
      r.writeHead(200, { 'Content-Type': 'text/event-stream' })
      r.write('retry: 200\n\n')
      this.#streams.add(r)
      return
    }
    let body = ''
    for await (const x of q) body += x
    this.seen.push({ method: q.method, path: name, body: body && JSON.parse(body), token: q.headers['x-cefiro-gpu-manager-token'] })
    const answer = this.answers[`${q.method} ${name}`]
    const own = q.method === 'GET' ? await fetch(`${demo}/api/${name}${search}`).then((x) => x.json()).catch(() => null) : null
    let a = answer ? await answer(own, body && JSON.parse(body)) : (own ?? new Reply(204))
    if (!(a instanceof Reply)) a = new Reply(200, a)
    r.writeHead(a.status, { 'Content-Type': 'application/json' })
    r.end(a.body === undefined ? undefined : JSON.stringify(a.body))
  }

  get connected() {
    return this.#streams.size > 0
  }
  asked = (method, path) => this.seen.filter((x) => x.method === method && x.path === path)

  send(event, data = {}) {
    for (const s of this.#streams) s.write(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`)
  }
  /** The machine has changed: edit(state) and tell the browser. */
  change(edit) {
    this.state = structuredClone(this.state)
    edit(this.state)
    this.send('state')
  }
  drop() {
    this.#down = true
    for (const s of this.#streams) s.destroy()
    this.#streams.clear()
  }
  back() {
    this.#down = false
  }
  close() {
    this.drop()
    this.server.closeAllConnections()
    this.server.close()
  }
}
