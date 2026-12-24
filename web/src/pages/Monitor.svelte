<script lang="ts">
  import { errorText, get, post } from '../lib/api'
  import { app } from '../lib/app.svelte'
  import { engineName, gb, mostly, num, tempName } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import { follow } from '../lib/logs.svelte'
  import type { Engine, History } from '../lib/types'
  import { busiest, userName, vfColor, vfTitle } from '../lib/vf'
  import Chart, { type Line, type Mark } from '../ui/Chart.svelte'
  import Help from '../ui/Help.svelte'
  import Icon from '../ui/Icon.svelte'
  import LogView from '../ui/LogView.svelte'
  import Notice from '../ui/Notice.svelte'
  import Page from '../ui/Page.svelte'

  const ranges = [
    { m: 5, name: '5 min' },
    { m: 15, name: '15 min' },
    { m: 60, name: '1 h' },
    { m: 360, name: '6 h' },
    { m: 1440, name: '24 h' },
    { m: 10080, name: t('7 días', '7 days') },
  ]
  let minutes = $state(15)
  /** Without it the lines go through every reading. */
  let smooth = $state(localStorage.getItem('smooth') !== 'no')
  $effect(() => localStorage.setItem('smooth', smooth ? 'yes' : 'no'))
  let history = $state.raw<History | null>(null)
  let error = $state('')
  const g = $derived(app.gpu)
  const card = $derived(app.gpu?.bdf)
  const s = $derived(app.sample)
  const mode = $derived(app.sample?.mode)
  /** Then the load is nothing, measured or not. */
  const resting = $derived(mode === 'asleep' || mode === 'idle')

  let shown = ''
  $effect(() => {
    const bdf = card
    const m = minutes
    void mode // the figures go, or come back, with it
    if (!bdf) return
    let dead = false
    let got = false
    const read = async () => {
      try {
        const h = await get<History>(`gpus/${bdf}/history?minutes=${m}`)
        if (dead) return
        history = h
        got = true
        error = ''
      } catch (e) {
        if (dead) return
        error = errorText(e)
        if (!got) history = null
      }
    }
    // With another period the charts stay until the new readings arrive.
    if (bdf !== shown) history = null
    shown = bdf
    read()
    // The points of a long period hardly change, but the figures are always the latest reading.
    const timer = setInterval(read, m <= 15 ? 2000 : 5000)
    return () => {
      dead = true
      clearInterval(timer)
    }
  })

  const engines: Engine['class'][] = ['render', 'compute', 'copy', 'decode', 'enhance']
  /** Only series that exist. A colour means a partition: what is not one has none. */
  /** The sensors whose value has frozen. */
  const frozen = $derived(new Set((s?.temps ?? []).filter((x) => x.stale).map((x) => `temp.${x.key}`)))
  function lines(list: [key: string, name: string, more?: Partial<Line>][], scale = 1): Line[] {
    const to = (x: number | null) => (x === null ? null : x * scale)
    return list.flatMap(([key, name, more]) => {
      const v = history?.series[key]
      return v?.some((x) => x !== null) ? [{ key, name, ...more, values: scale === 1 ? v : v.map(to), now: to(history?.now[key] ?? (resting && /^(engine|vf)\./.test(key) ? 0 : null)), old: frozen.has(key) }] : []
    })
  }
  const stuck = $derived(t('El sensor de temperatura lleva un rato dando el mismo valor.', 'The temperature sensor has been giving the same value for a while.'))
  /** Which of the temperatures on show are not to be trusted. */
  function aged(list: Line[]) {
    const old = list.filter((l) => l.old)
    if (!old.length) return ''
    return (old.length === 1 ? t('Puede ser antigua', 'May be old') : t('Pueden ser antiguas', 'May be old')) + (old.length < list.length ? `: ${old.map((l) => l.name).join(', ')}` : '')
  }
  const memoryTemps = $derived(Object.keys(history?.series ?? {}).filter((k) => k.startsWith('temp.vram_ch_')).sort((a, b) => a.localeCompare(b, 'en', { numeric: true })))
  interface Tile {
    id: string
    title: string
    unit: string
    lines: Line[]
    max?: number
    digits?: number
    note?: string
    help?: string
    big?: boolean
    lanes?: boolean
    head?: Pick<Line, 'now' | 'name'>
  }
  /** In sections, each with what is read together. */
  const sections = $derived.by(() => {
    const vfs = g?.vfs ?? []
    const temps = lines([['temp.pkg', 'GPU'], ['temp.vram', 'VRAM'], ['temp.mctrl', tempName('mctrl')], ['temp.pcie', 'PCIe']])
    const chips = lines(memoryTemps.slice(0, 8).map((k) => [k, tempName(k.slice(5))]))
    const suspect = s?.power.pkgSuspect
    const work = lines(engines.map((e) => [`engine.${e}`, engineName(e)]))
    const top = busiest(work.flatMap((l) => (l.now === null ? [] : [{ class: l.key.slice(7) as Engine['class'], pct: l.now }])))
    const all: { id: string; title: string; hue: 'use' | 'heat' | 'memory'; charts: Tile[] }[] = [
      {
        id: 'use',
        title: t('Trabajo', 'Work'),
        hue: 'use',
        charts: [
          {
            id: 'vfs',
            title: t('Uso por partición', 'Load by partition'),
            unit: '%',
            max: 100,
            big: true,
            note: vfs.length > 8 ? t('Se dibujan las ocho primeras', 'The first eight are drawn') : '',
            lines: vfs.length
              ? lines([...vfs.slice(0, 8).map((v): [string, string, Partial<Line>] => [`vf.${v.n}`, v.label || v.users[0]?.name || vfTitle(v), { color: vfColor(v.n) }]), ['vf.0', 'Host', { color: 'var(--c0)' }]])
              : [],
          },
          { id: 'engines', title: t('Uso por motor', 'Load by engine'), unit: '%', max: 100, lanes: true, lines: work, head: { now: top?.pct ?? null, name: top && top.pct >= 0.5 ? mostly(top.class) : '' } },
        ],
      },
      {
        id: 'heat',
        title: t('Temperatura y consumo', 'Temperature and power'),
        hue: 'heat',
        charts: [
          { id: 'temp', title: t('Temperaturas', 'Temperatures'), unit: '°C', note: aged(temps), lines: temps },
          {
            id: 'power',
            title: t('Consumo', 'Power'),
            unit: 'W',
            digits: 1,
            help: suspect ? t('No se muestra el consumo del chip: con el firmware golden ese contador marca más que la tarjeta entera.', "The chip's own reading is not shown: with the golden firmware that counter reads more than the whole card.") : '',
            lines: lines([['power.card', t('Tarjeta', 'Card')], ...(suspect ? [] : [['power.pkg', 'Chip'] as [string, string]]), ['power.vram', 'VRAM'], ['power.cap', t('Límite', 'Limit'), { dashed: true }]]),
          },
          { id: 'fan', title: t('Ventiladores', 'Fans'), unit: 'rpm', lines: lines([['fan.1', t('Ventilador 1', 'Fan 1')], ['fan.2', t('Ventilador 2', 'Fan 2')], ['fan.3', t('Ventilador 3', 'Fan 3')]]) },
          { id: 'vramtemp', title: t('Chips de memoria', 'Memory chips'), unit: '°C', note: aged(chips) || (memoryTemps.length > 8 ? t('Se dibujan los ocho primeros', 'The first eight are drawn') : ''), lines: chips },
        ],
      },
      {
        id: 'memory',
        title: t('Memoria, frecuencia y tráfico', 'Memory, clock and traffic'),
        hue: 'memory',
        charts: [
          { id: 'vram', title: t('Memoria ocupada o reservada', 'Memory in use or reserved'), unit: 'GiB', digits: 1, max: s?.vram.total ? Math.round(s.vram.total / 2 ** 30) : undefined, lines: lines([['vram.used', t('Memoria', 'Memory'), { steps: true }]], 1 / 2 ** 30) },
          { id: 'clock', title: t('Frecuencia', 'Clock'), unit: 'MHz', lines: lines([['clock.0', t('Gráficos y cálculo', 'Graphics and compute')], ['clock.1', t('Vídeo', 'Video')]]) },
          { id: 'bandwidth', title: t('Tráfico de la memoria', 'Memory traffic'), unit: 'GB/s', digits: 1, lines: lines([['vram.gbps', t('Memoria', 'Memory')]]) },
          { id: 'pcie', title: t('Tráfico PCIe', 'PCIe traffic'), unit: 'MB/s', lines: lines([['pcie.rx', t('Recibe', 'Received')], ['pcie.tx', t('Envía', 'Sent')]]) },
        ],
      },
    ]
    return all.map((x) => ({ ...x, charts: x.charts.filter((c) => c.lines.length) })).filter((x) => x.charts.length)
  })
  // What the system wrote in the meantime goes on top of the charts: a peak is easier to
  // understand next to the machine that was starting.
  const logs = follow(
    () => (app.tab === 'logs' ? undefined : card),
    () => 0,
    () => 10000,
  )
  const marks = $derived.by<Mark[]>(() => {
    const l = logs.value
    if (!l || !history) return []
    const from = history.from
    const seen = new Set<string>()
    const rank = { info: 0, warn: 1, serious: 2 }
    return l.lines
      .flatMap((x): Mark[] => {
        const m = x.means ? l.means[x.means] : undefined
        const level = x.level === 'ok' ? 'info' : x.level
        const title = x.own ? tx(x.own) : x.means === 'pass.reset' && x.vf ? t(`Una máquina toma o deja «${vfName(x.vf)}»`, `A machine takes or leaves “${vfName(x.vf)}”`) : m && !m.harmless && level !== 'info' ? tx(m.text) : ''
        // What goes on repeating is a single line: it is seen where it began and where it was last.
        return title ? [x.t, x.last ?? x.t].map((at) => ({ t: at, title, level })) : []
      })
      .filter((x) => {
        // A mark for each thing that happened, not for each one that was written.
        const key = `${x.title}${Math.round(x.t / 60e3)}`
        return x.t >= from && !seen.has(key) && seen.add(key)
      })
      .sort((a, b) => rank[b.level] - rank[a.level] || b.t - a.t)
      .slice(0, 60)
  })
  function vfName(n: number) {
    const v = g?.vfs.find((x) => x.n === n)
    return v ? v.label || (v.users[0] ? userName(v.users[0]) : vfTitle(v)) : t(`Partición ${n}`, `Partition ${n}`)
  }

  const reasons: Record<string, () => string> = {
    pl1: () => t('límite de consumo sostenido', 'sustained power limit'),
    pl2: () => t('límite de consumo', 'power limit'),
    pl4: () => t('pico de corriente', 'current peak'),
    thermal: () => t('temperatura', 'temperature'),
    fw_60c: () => t('tope de 60 °C de este firmware', "this firmware's 60 °C cap"),
    prochot: () => t('aviso térmico del equipo', 'thermal signal from the machine'),
    vr_thermalert: () => t('reguladores de tensión calientes', 'hot voltage regulators'),
    vr_tdc: () => t('límite de los reguladores de tensión', 'voltage regulator limit'),
    ratl: () => t('límite térmico medio', 'average thermal limit'),
  }
  const throttle = $derived([...new Set((s?.gts ?? []).flatMap((x) => x.throttle ?? []))])
  let refreshing = $state(false)
  async function refresh() {
    if (!g) return
    refreshing = true
    try {
      await post(`gpus/${g.bdf}/refresh`)
    } catch (e) {
      app.fail(e)
    } finally {
      refreshing = false
    }
  }
</script>

{#snippet wake()}
  <div class="wake"><button class="btn small" disabled={refreshing} onclick={refresh}><Icon name="refresh" /> {t('Refrescar sensores', 'Refresh sensors')}</button></div>
{/snippet}

<Page
  icon="monitor"
  title={t('Monitor', 'Monitor')}
  tabs={[
    { name: t('Medidas', 'Readings'), href: '#/monitor', here: app.tab !== 'logs' },
    { name: t('Registros', 'Logs'), href: '#/monitor/logs', here: app.tab === 'logs' },
  ]}
>
  {#if app.tab === 'logs'}
    <LogView />
  {:else}
  {#if g && g.driver !== 'xe'}
    <Notice level="warn" title={t('Ahora mismo no se puede medir desde el host', 'It cannot be measured from the host right now')} help={t('Sus sensores solo los ve la máquina virtual que la tenga.', 'Only the virtual machine that has it can see its sensors.')}>
      <p>{t(`La tarjeta la lleva ${g.driver || 'nadie'} en lugar de xe`, `The card is held by ${g.driver || 'nobody'} instead of xe`)}</p>
    </Notice>
  {:else if s?.mode === 'silent'}
    <Notice level="warn" title={t('La tarjeta no contesta, o se está escribiendo su firmware', 'The card does not answer, or its firmware is being written')} help={t('Las medidas vuelven solas cuando se pueda leer.', 'The readings come back by themselves when it can be read.')}>
      <p>{t('Mientras se escribe el firmware no apagues ni reinicies el host. Si no se está escribiendo y sigue así, puede que haga falta reiniciarlo.', 'While the firmware is being written, do not turn off or restart the host. If it is not being written and this goes on, the host may need a restart.')}</p>
    </Notice>
  {:else if s?.mode === 'asleep' || s?.mode === 'idle'}
    <Notice title={s.mode === 'asleep' ? t('La tarjeta está dormida', 'The card is asleep') : t('La tarjeta está en reposo', 'The card is idle')} help={t('Leer los sensores a menudo puede impedir que baje el consumo, así que se espacian las lecturas hasta que vuelva a trabajar.', 'Reading the sensors often can keep it from saving power, so readings are spaced out until it works again.') + (frozen.size ? `\n${stuck}` : '')}>
      {#if frozen.size}<p>{t('La temperatura puede ser antigua', 'The temperature may be old')}</p>{/if}
      {@render wake()}
    </Notice>
  {:else if frozen.size}
    <Notice title={t('La temperatura puede ser antigua', 'The temperature may be old')} help={stuck}>
      {@render wake()}
    </Notice>
  {/if}
  {#if throttle.length}
    {const names = $derived(throttle.map((r) => reasons[r]?.() ?? r).join(', '))}
    {const usual = $derived(throttle.every((r) => r === 'pl2' || r === 'pl1'))}
    <Notice
      level={usual ? 'info' : 'warn'}
      title={t(`Frena por: ${names}`, `Slowed by: ${names}`)}
      help={usual
        ? t('La tarjeta ha llegado al límite de consumo que tiene puesto ahora. Si le pediste a Cefiro que no pase de una temperatura, puede haberlo bajado él.', 'The card has reached the power limit that is set now. If you asked Cefiro to keep it under a temperature, it may have lowered it.')
        : throttle.includes('fw_60c')
          ? t('El firmware público de la B50 baja la frecuencia hacia los 60 °C.', "The B50's public firmware lowers the clock at about 60 °C.")
          : ''}
    >
      {#if usual}<p>{t('Es normal.', 'This is normal.')} <a href="#/tuning">{t('Ver en Rendimiento', 'See it on Performance')}</a></p>{/if}
      {#if throttle.includes('fw_60c')}<p>{t('Puedes pedirle a Cefiro que la mantenga más fresca.', 'You can ask Cefiro to keep it cooler.')} <a href="#/tuning">{t('Ir a Rendimiento', 'Go to Performance')}</a></p>{/if}
    </Notice>
  {/if}
  {#if error}<Notice level="danger" title={error} />{/if}

  {#if history}
    <div class="bar">
      <div class="segmented" role="group" aria-label={t('Periodo', 'Period')}>
        {#each ranges as r (r.m)}<button aria-pressed={minutes === r.m} onclick={() => (minutes = r.m)}>{r.name}</button>{/each}
      </div>
      <div class="helped">
        <label class="check small"><input type="checkbox" bind:checked={smooth} /> {t('Suavizar las líneas', 'Smooth the lines')}</label>
        <Help about={t('Las líneas de las gráficas', 'The lines of the charts')}>
          <p>{t('Suavizadas, cada punto es la media de sus vecinos. Al pasar por encima se lee entre qué valores se ha movido.', 'Smoothed, every point is the average of its neighbours. Pointing at one tells between which values it has moved.')}</p>
          {#if marks.length && sections.length}<p>{t('Las líneas verticales de puntos son cambios, avisos y VM que arrancan o se apagan.', 'The vertical dotted lines are changes, warnings and VMs that start or stop.')} <a href="#/monitor/logs">{t('Ver en Registros', 'See them in Logs')}</a></p>{/if}
        </Help>
      </div>
    </div>
    {#each sections as x (x.id)}
      <section class="group" aria-labelledby="m-{x.id}">
        <h2 id="m-{x.id}">{x.title}</h2>
        <div class="grid" data-count={x.charts.length} data-lead={x.charts[0]?.id}>
          {#each x.charts as c (c.id)}
            <Chart title={c.title} unit={c.unit} lines={c.lines} from={history.from} step={history.step} max={c.max} digits={c.digits ?? 0} note={c.note ?? ''} help={c.help ?? ''} hue={x.hue} {marks} {smooth} big={c.big} lanes={c.lanes} head={c.head} />
          {/each}
        </div>
      </section>
    {:else}
      <p class="muted">{t('Todavía no hay lecturas de este periodo', 'There are no readings for this period yet')}</p>
    {/each}
  {/if}

  {#if s?.clients?.length}
    <section class="panel stack">
      <h2>{t('Programas del host que usan la tarjeta', 'Host programs using the card')}</h2>
      <div class="scroll-x">
        <table>
          <thead><tr><th>PID</th><th>{t('Programa', 'Program')}</th><th>VRAM</th><th>{t('Uso', 'Load')}</th></tr></thead>
          <tbody>
            {#each s.clients as c (c.pid)}
              <tr class="num"><td>{c.pid}</td><td>{c.name}</td><td>{gb(c.vram)}</td><td>{(c.engines ?? []).filter((e) => e.pct >= 0.5).map((e) => `${engineName(e.class)} ${num(e.pct)} %`).join(', ') || '–'}</td></tr>
            {/each}
          </tbody>
        </table>
      </div>
    </section>
  {/if}
  {/if}
</Page>

<style>
  .bar {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px 24px;
  }
  .check {
    display: flex;
    align-items: center;
    gap: 8px;
    cursor: pointer;
  }
  .group {
    display: grid;
    gap: 12px;
    margin-top: 8px;
    grid-template-columns: minmax(0, 1fr);
  }
  /* A row is always full: as many columns as charts, or half of them. */
  .grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 16px;
  }
  .grid[data-count='1'] {
    grid-template-columns: minmax(0, 1fr);
  }
  .grid[data-lead='vfs'] {
    grid-template-columns: minmax(0, 2.2fr) minmax(320px, 1fr);
  }
  @container page (min-width: 1160px) {
    .grid[data-count='3'] {
      grid-template-columns: repeat(3, minmax(0, 1fr));
    }
    .grid[data-count='4'] {
      grid-template-columns: repeat(4, minmax(0, 1fr));
    }
  }
  @container page (max-width: 1159px) {
    .grid[data-count='3'] > :global(:last-child) {
      grid-column: 1 / -1;
    }
  }
  @container page (max-width: 900px) {
    .grid[data-lead='vfs'] {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  @container page (max-width: 640px) {
    .grid {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  .wake {
    margin: 8px 0 4px;
  }
</style>
