import { ApiError, errorText, get, hasToken, keepToken, onAnswer, onExpired, post } from './api'
import type { GPU, Job, Plan, PlanRequest, Sample, Session, State, Text } from './types'

export type Page = 'overview' | 'monitor' | 'partitions' | 'firmware' | 'boot' | 'tuning' | 'downloads' | 'doctor' | 'settings'
const pages: Page[] = ['overview', 'monitor', 'partitions', 'firmware', 'boot', 'tuning', 'downloads', 'doctor', 'settings']

class App {
  session = $state<Session | null>(null)
  state = $state.raw<State | null>(null)
  /** Last sample of each card. */
  samples = $state.raw<Record<string, Sample>>({})
  jobs = $state.raw<Record<string, Job>>({})
  /** The job on screen. */
  openJob = $state('')
  /** Jobs seen running here that failed, or left something to do, while they were not on screen. */
  untold = $state.raw<string[]>([])
  plan = $state.raw<Plan | null>(null)
  planning = $state(false)
  online = $state(true)
  error = $state('')
  page = $state<Page>('overview')
  /** The part of a page that has several: what follows its name in the address. */
  tab = $state('')
  chosen = $state(localStorage.getItem('gpu') ?? '')
  /** Grows when what the pages read apart from the state may be old, as when a job
   * finishes or the connection comes back. */
  epoch = $state(0)
  /** Grows when Cefiro has looked for something to download, or starts or ends doing it. */
  looked = $state(0)
  #own = new Map<string, () => boolean>()
  #unchanged = () => true
  #applied = $state<Record<string, number>>({})

  gpu = $derived<GPU | null>(this.state?.gpus.find((g) => g.bdf === this.chosen) ?? this.state?.gpus[0] ?? null)
  sample = $derived<Sample | null>(this.gpu ? (this.samples[this.gpu.bdf] ?? null) : null)
  job = $derived<Job | null>(this.jobs[this.openJob] ?? null)
  /** What somebody asked for. What Cefiro downloads by itself is told on its page. */
  running = $derived<Job | null>(Object.values(this.jobs).find((j) => j.status === 'running' && !j.auto) ?? null)
  readOnly = $derived(this.session?.readOnly ?? false)
  /** What the cards are, as opposed to what they are doing. */
  cards = $derived(JSON.stringify((this.state?.gpus ?? []).map((g) => [g.bdf, g.driver, g.mei, g.survivability, g.totalVfs, g.hwTotalVfs, g.vfWindow])))

  #events: EventSource | null = null
  #retry: ReturnType<typeof setTimeout> | null = null
  /** The last error that came from having no connection: it goes away with the next answer. */
  #unreachable = ''
  #asked = 0
  #shown = 0

  constructor() {
    onExpired(() => this.#leave())
    onAnswer(() => {
      if (this.error === this.#unreachable) this.error = ''
    })
    const route = () => {
      const [p, tab = ''] = location.hash.slice(2).split('/')
      this.page = pages.includes(p as Page) ? (p as Page) : 'overview'
      this.tab = tab
    }
    route()
    addEventListener('hashchange', () => {
      route()
      scrollTo(0, 0)
    })
  }

  go(p: Page) {
    location.hash = '#/' + p
  }

  choose(bdf: string) {
    this.chosen = bdf
    localStorage.setItem('gpu', bdf)
  }

  /** How many changes of a kind have been made to a card since the page was opened.
   * When it grows, what the person was preparing there is done. */
  applied(kind: string, bdf = '') {
    return this.#applied[`${kind} ${bdf}`] ?? 0
  }

  #clearRetry() {
    if (this.#retry !== null) {
      clearTimeout(this.#retry)
      this.#retry = null
    }
  }

  #scheduleStart(ms: number) {
    this.#clearRetry()
    this.#retry = setTimeout(() => {
      this.#retry = null
      void this.start()
    }, ms)
  }

  async start() {
    this.#clearRetry()
    try {
      const s = await get<Session>('session')
      // With the cookie but without the token everything would fail on applying. The demo has neither.
      if (!s.authenticated || !(s.simulated || hasToken())) return this.#leave()
      this.session = s
      await this.reload()
      if (!this.#events) {
        const jobs = await get<Job[]>('jobs')
        // Those known from an earlier session stay as they were: #catchUp notices which have ended.
        this.jobs = { ...Object.fromEntries(jobs.map((j) => [j.id, j])), ...this.jobs }
        this.openJob = jobs.find((j) => j.status === 'running' && !j.auto)?.id ?? this.openJob
      }
      this.#listen()
    } catch (e) {
      this.fail(e)
      this.#scheduleStart(4000)
    }
  }

  async reload() {
    const mine = ++this.#asked
    const s = await get<State>('state')
    if (mine < this.#shown) return // a slow answer must not bring back an older state
    this.#shown = mine
    this.state = s
  }

  fail(e: unknown) {
    if (e instanceof ApiError && e.status === 401) return // the login page is already there
    this.error = errorText(e)
    if (e instanceof ApiError && e.status === 0) this.#unreachable = this.error
  }

  /** Back to the login page. */
  #leave() {
    this.#clearRetry()
    keepToken()
    this.#events?.close()
    this.#events = null
    this.plan = null
    this.openJob = ''
    this.untold = []
    this.state = null
    this.error = ''
    this.session = { authenticated: false }
  }

  #listen() {
    this.#events?.close()
    const s = new EventSource('/api/events')
    this.#events = s
    s.onopen = () => {
      const back = !this.online
      this.online = true
      this.#catchUp(back)
    }
    s.onerror = () => {
      this.online = false
      if (s.readyState !== EventSource.CLOSED) return
      // The server refused: either the session ended or it is restarting.
      this.#scheduleStart(3000)
    }
    s.addEventListener('state', () => this.reload().catch((e) => this.fail(e)))
    s.addEventListener('downloads', () => this.looked++)
    s.addEventListener('sample', (m) => {
      const x: Sample = JSON.parse(m.data)
      this.samples = { ...this.samples, [x.bdf]: x }
    })
    s.addEventListener('job', (m) => {
      const ended = this.#merge([JSON.parse(m.data)])
      if (ended.length) this.#settle(ended)
    })
  }

  /** The stream only tells what happens while it is open: reads what it may have
   * missed. back: it was open before, so what the pages read is old too. */
  async #catchUp(back: boolean) {
    let ended: Job[] = []
    try {
      const held = Object.values(this.jobs).filter((j) => j.status === 'running')
      const list = await get<Job[]>('jobs')
      const lost = held.filter((j) => !list.some((x) => x.id === j.id))
      if (lost.length) {
        // Cefiro has restarted. Its log keeps the jobs that got to the end.
        const log = await get<Job[]>('audit')
        list.push(...lost.map((j) => log.find((x) => x.id === j.id) ?? cut(j)))
      }
      ended = this.#merge(list)
    } catch (e) {
      this.fail(e)
    }
    await this.#settle(ended, back)
  }

  /** Takes in what the server says about some jobs, and returns those that have just
   * ended. Lists come without the logs, and may be older than the last event. */
  #merge(list: Job[]): Job[] {
    const jobs = { ...this.jobs }
    const ended: Job[] = []
    for (const j of list) {
      const before = jobs[j.id]
      const bare = !j.log?.length
      if (before?.finished && bare) continue
      jobs[j.id] = before && bare && !j.finished ? { ...j, log: before.log } : j
      if (!j.finished || before?.finished) continue
      ended.push(j)
      if (before && !j.auto && j.id !== this.openJob && (j.status === 'failed' || j.afterDo?.length)) this.untold = [...this.untold, j.id]
    }
    this.jobs = jobs
    return ended
  }

  /** Reads the state and only then tells the pages: told before, they would start
   * over from the old one. */
  async #settle(ended: Job[], back = false) {
    await this.reload().catch((e) => this.fail(e))
    for (const j of ended) {
      const current = this.#own.get(j.id)
      this.#own.delete(j.id)
      if (j.status === 'done' && current?.()) this.#applied[`${j.kind} ${j.gpu ?? ''}`] = this.applied(j.kind, j.gpu) + 1
    }
    if (back) this.looked++
    if (back || ended.length) this.epoch++
  }

  /** What had the focus when a plan was asked for. */
  from: Element | null = null

  /** Asks the server what a change would do, and shows it for review. */
  async propose(r: PlanRequest, draft?: () => unknown) {
    if (this.planning) return
    const before = JSON.stringify(draft?.())
    this.#unchanged = () => JSON.stringify(draft?.()) === before
    this.from = document.activeElement
    this.planning = true
    this.error = ''
    try {
      this.plan = await post<Plan>('plans', r)
    } catch (e) {
      this.fail(e)
    } finally {
      this.planning = false
    }
  }

  /** Shows the next job that has something to say, unless there is a dialog already. */
  tell() {
    if (this.untold.includes(this.openJob)) this.untold = this.untold.filter((id) => id !== this.openJob)
    else if (!this.openJob && !this.plan && !this.planning) this.openJob = this.untold[0] ?? ''
  }

  async apply(acks: string[], phrase: string) {
    const p = this.plan
    if (!p) return
    const current = this.#unchanged
    const j = await post<Job>(`plans/${p.id}/apply`, { acks, phrase })
    this.#own.set(j.id, current)
    const known = this.jobs[j.id]
    if (!known || j.finished) this.jobs = { ...this.jobs, [j.id]: j }
    // A very short job can finish over SSE before the POST response arrives.
    const end = known?.finished ? known : j
    if (end.finished) void this.#settle([end])
    if (this.plan?.id === p.id) this.plan = null
    this.openJob = j.id
  }

  async logout() {
    try {
      await post('logout')
      keepToken()
      location.reload()
    } catch (e) {
      this.fail(e)
    }
  }
}

const cutText = {
  es: 'Cefiro se ha reiniciado antes de que acabara, así que el cambio puede haberse quedado a medias. Mira cómo está la tarjeta antes de repetirlo.',
  en: 'Cefiro restarted before it finished, so the change may be half done. Look at how the card is before doing it again.',
}
const cutDownload = {
  es: 'Cefiro se ha reiniciado antes de que acabara la descarga. Puedes repetirla.',
  en: 'Cefiro restarted before the download finished. You can do it again.',
}
const cutTexts: Record<string, Text> = {
  'firmware.fetch': cutDownload,
  'driver.fetch': cutDownload,
  // igsc outlives Cefiro on purpose, because a write must not be cut.
  'firmware.flash': {
    es: 'Cefiro se ha reiniciado mientras se escribía el firmware. La escritura puede seguir en marcha: no apagues ni reinicies el host. La página Firmware dice cuándo ha terminado.',
    en: 'Cefiro restarted while the firmware was being written. The write may still be going on: do not turn off or restart the host. The Firmware page says when it has finished.',
  },
}

/** A job whose end nobody saw. */
function cut(j: Job): Job {
  const loose = j.kind === 'firmware.flash'
  const now = loose ? 'pending' : 'failed' // what was running
  return {
    ...j,
    loose,
    status: 'failed',
    noCancel: false,
    finished: new Date().toISOString(),
    steps: (j.steps ?? []).map((s) => ({ ...s, status: s.status === 'running' ? now : s.status === 'pending' ? 'skipped' : s.status })),
    error: cutTexts[j.kind] ?? cutText,
    afterDo: null,
  }
}

export const app = new App()

/** For an effect: does something in 5 s if a condition still holds. With "not loading"
 * in the condition it repeats, and no request cuts short a slow one. */
export function in5s(on: boolean, f: () => void) {
  if (!on) return
  const wait = setTimeout(f, 5000)
  return () => clearTimeout(wait)
}

/** Reads something from the API, and again whenever its path or the machine changes.
 * The path must come from plain values, not from the card object: that one is new
 * every time the state is read. */
export function resource<T>(path: () => string | null) {
  let value = $state.raw<T | null>(null)
  let error = $state('')
  let loading = $state(true)
  let cut = $state(false)
  let turn = 0
  let last: string | null = null
  async function load() {
    const p = path()
    const mine = ++turn
    if (p !== last) {
      value = null // it is about another card
      error = ''
      cut = false
    }
    last = p
    if (!p) {
      loading = false
      return
    }
    loading = true
    try {
      const v = await get<T>(p)
      if (mine !== turn) return
      value = v
      error = ''
      cut = false
    } catch (e) {
      if (mine !== turn) return
      error = errorText(e)
      cut = e instanceof ApiError && e.status === 0
    } finally {
      if (mine === turn) loading = false
    }
  }
  $effect(() => {
    void app.epoch
    void app.cards
    void path()
    void load()
    return () => {
      turn++
    }
  })
  // A short cut may leave the event stream open, and then nobody tells that it is over.
  $effect(() => in5s(cut && !loading, load))
  return {
    get value() {
      return value
    },
    get error() {
      return error === app.error ? '' : error // said once is enough
    },
    get loading() {
      return loading
    },
    reload: load,
  }
}
