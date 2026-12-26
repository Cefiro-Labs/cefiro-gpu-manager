<script module lang="ts">
  export interface Line {
    key: string
    name: string
    /** Only a partition has one. The rest take the tones of their chart. */
    color?: string
    values: (number | null)[]
    /** The latest reading, whatever the period, or null when it is not being measured. */
    now: number | null
    /** That reading may not be from now: its sensor has frozen. */
    old?: boolean
    /** A limit, not a reading. */
    dashed?: boolean
    /** It jumps from one value to the next: an average would make up others. */
    steps?: boolean
  }
  /** Something that happened, on top of every chart. */
  export interface Mark {
    t: number
    title: string
    level: 'serious' | 'warn' | 'info'
  }
</script>

<script lang="ts">
  import { curve, join, levels, moments, soften, stretches, type Soft } from '../lib/curve'
  import { num } from '../lib/format'
  import { lang, t } from '../lib/i18n.svelte'
  import Self from './Chart.svelte'
  import Dialog from './Dialog.svelte'
  import Help from './Help.svelte'
  import Icon from './Icon.svelte'

  let {
    title,
    unit,
    lines,
    from,
    step,
    max,
    digits = 0,
    note = '',
    help = '',
    hue = 'use',
    marks = [],
    big = false,
    lanes = false,
    head,
    large = false,
  }: {
    title: string
    unit: string
    lines: Line[]
    from: number
    step: number
    /** Fixed top of the axis, for percentages. */
    max?: number
    digits?: number
    /** What the lines lack, or whether they can be trusted. */
    note?: string
    help?: string
    /** What it measures: work, heat and power, or memory. */
    hue?: 'use' | 'heat' | 'memory'
    marks?: Mark[]
    /** The one that leads the page. */
    big?: boolean
    /** A lane for each line instead of all of them on top of each other. */
    lanes?: boolean
    /** What the lanes come to, on top of them. */
    head?: Pick<Line, 'now' | 'name'>
    /** On its own in a dialog. */
    large?: boolean
  } = $props()

  const id = $props.id()
  let width = $state(400)
  let hover = $state<number | null>(null)
  /** The only line on show, when the person has asked for one. */
  let only = $state('')
  let open = $state(false)

  const count = $derived(Math.max(2, ...lines.map((l) => l.values.length)))
  const active = $derived(hover !== null && hover >= 0 && hover < count ? hover : null)
  const limit = $derived(lines.find((l) => l.dashed))
  const readings = $derived(lines.filter((l) => !l.dashed))
  const shown = $derived(readings.some((l) => l.key === only) ? readings.filter((l) => l.key === only) : readings)
  /** How far the average reaches: about one hundredth of the period on each side. */
  const reach = $derived(Math.max(1, Math.round(count / 100)))
  /** How many missing readings are only late ones. Where a point stands for several, a hole is a hole. */
  const late = $derived(step <= 2000 ? 2 : 0)
  const soft = $derived(new Map<string, Soft>(lines.map((l) => [l.key, l.steps || l.dashed ? { mean: l.values, low: l.values, high: l.values } : soften(join(l.values, late), reach)])))
  const drawn = (l: Line) => soft.get(l.key)?.mean ?? l.values

  /** Each line keeps its tone, whichever are on show. */
  const tones = $derived(
    new Map(
      readings.map((l, i) => [
        l.key,
        l.color ?? (readings.length > 4 ? `color-mix(in oklab, var(--h1), var(--h2) ${Math.round((100 * i) / (readings.length - 1))}%)` : (['var(--h1)', 'var(--h2)', 'var(--ink-3)', 'var(--line-strong)'][i] ?? 'var(--ink-3)')),
      ]),
    ),
  )
  const tone = (l: Line) => tones.get(l.key) ?? 'var(--ink-3)'
  const filled = (l: Line) => lanes || (l.color ? shown.length < 4 : shown.length < 3 || l.key === shown[0]?.key)

  const show = (v: number | null | undefined) => (v === null || v === undefined ? '–' : `${num(v, digits)} ${unit}`)

  const top = 10
  const bottom = 24
  const right = $derived(lanes ? 64 : 8)
  const H = $derived(lanes ? top + (large ? 76 : 60) * lines.length + bottom : large ? 420 : big ? 268 : 168)
  const peak = $derived(Math.max(0, ...[...shown, ...(limit ? [limit] : [])].flatMap((l) => drawn(l).map((v) => v ?? 0))))
  const ticks = $derived(max && max > 0 ? (big || large ? [0, max / 4, max / 2, (3 * max) / 4, max] : [0, max / 2, max]) : levels(peak, big || large ? 5 : 3))
  const ceiling = $derived(max && max > 0 ? max : (ticks.at(-1) || 1))
  /** Decimals only where they say something. */
  const decimals = $derived(Math.min(6, Math.max(0, -Math.floor(Math.log10(ticks[1] || 1))) + 1))
  const tick = (v: number) => (v === 0 && !lanes ? '0' : `${num(v, (ticks[1] ?? 1) % 1 ? decimals : 0)} ${unit}`)
  /** 6.7 is the width of a character there. */
  const left = $derived(lanes ? 112 : Math.max(...ticks.map((v) => tick(v).length)) * 6.7 + 10)
  const x = (i: number) => left + (i / (count - 1)) * (width - left - right)
  /** In lanes, k says which one. */
  const y = (v: number, k = 0) => {
    const f = 1 - Math.min(Math.max(v, 0), ceiling) / ceiling
    const h = (H - top - bottom) / lines.length
    return lanes ? top + k * h + 8 + f * (h - 8) : top + f * (H - top - bottom)
  }
  const drawing = (l: Line, k: number) => {
    // One point for every three pixels is all that an eye can follow.
    const keep = !l.steps && !l.dashed ? Math.max(1, Math.floor(count / Math.max(1, (width - left - right) / 3))) : 1
    const parts = stretches(drawn(l), keep, Math.floor(from / step), (i, v) => [x(i), y(v, k)])
    const path = parts.map((p) => (!l.steps && !l.dashed ? curve(p) : p.map(([a, b], i) => `${i ? 'L' : 'M'}${a.toFixed(1)} ${b.toFixed(1)}`).join('')))
    const floor = y(0, k).toFixed(1)
    return {
      path: path.join(''),
      area: parts.map((p, i) => `${path[i]}L${p.at(-1)?.[0].toFixed(1)} ${floor}L${p[0]?.[0].toFixed(1)} ${floor}Z`).join(''),
      // A reading with gaps on both sides would not be drawn by a line.
      dots: parts.filter((p) => p.length === 1).flat(),
    }
  }

  const locale = $derived(lang.value === 'es' ? 'es-ES' : 'en-GB')
  const span = $derived((count - 1) * step)
  const times = $derived(moments(from, from + span, Math.floor((width - left - right) / 84)))
  const clock = $derived.by(() => {
    const f = new Intl.DateTimeFormat(locale, times.step >= 24 * 3600e3 ? { weekday: 'short', day: 'numeric' } : span > 26 * 3600e3 ? { weekday: 'short', hour: '2-digit', minute: '2-digit' } : { hour: '2-digit', minute: '2-digit' })
    return (at: number) => f.format(at)
  })
  const moment = $derived.by(() => {
    const f = new Intl.DateTimeFormat(locale, { ...(span > 23 * 3600e3 ? { weekday: 'short', day: 'numeric' } : {}), hour: '2-digit', minute: '2-digit', ...(step < 60e3 ? { second: '2-digit' } : {}) })
    return (i: number) => f.format(from + i * step)
  })
  /** The label of the first or the last one stays inside. */
  const anchor = (at: number) => (at < left + 18 ? 'start' : at > width - right - 18 ? 'end' : 'middle')

  // The ones that happened together share a mark, with the colour of the worst.
  const flags = $derived.by(() => {
    const out: { at: number; list: Mark[] }[] = []
    for (const m of marks) {
      const place = (m.t - from) / step
      if (place < 0 || place > count) continue // the last point stands for what comes after it too
      const at = Math.min(x(place), width - right)
      const near = out.find((f) => Math.abs(f.at - at) < 10)
      if (near) near.list.push(m)
      else out.push({ at, list: [m] })
    }
    return out
  })
  const worst = (list: Mark[]) => (['serious', 'warn'] as const).find((v) => list.some((m) => m.level === v)) ?? 'info'
  const flagged = $derived(active === null ? undefined : flags.toSorted((a, b) => Math.abs(a.at - x(active)) - Math.abs(b.at - x(active))).find((f) => Math.abs(f.at - x(active)) < 8))
  /** What the average hides at a moment, when it is worth saying. */
  const range = (l: Line, i: number) => {
    const s = soft.get(l.key)
    const [a, b] = [s?.low[i] ?? null, s?.high[i] ?? null]
    return a !== null && b !== null && b - a > ceiling / 20 ? t(`${num(a, digits)} a ${num(b, digits)}`, `${num(a, digits)} to ${num(b, digits)}`) : ''
  }

  function point(e: PointerEvent) {
    if (width <= left + right || count < 2) return
    const r = (e.currentTarget as Element).getBoundingClientRect()
    hover = Math.max(0, Math.min(count - 1, Math.round(((e.clientX - r.left - left) / (width - left - right)) * (count - 1))))
  }
  function key(e: KeyboardEvent) {
    if (e.key === 'Escape' && active !== null) {
      e.preventDefault()
      hover = null
      return
    }
    const d = { ArrowLeft: -1, ArrowRight: 1 }[e.key]
    if (!d || count < 2) return
    e.preventDefault()
    hover = Math.max(0, Math.min(count - 1, (active ?? count - 1) + d * Math.max(1, reach)))
  }
  const heads = $derived(shown.slice(0, 2))
  const toggleLabel = (l: Line) => only === l.key ? t('Ver todas las series', 'Show all series') : t(`Ver solo ${l.name}`, `Show only ${l.name}`)
</script>

<figure class={['panel', hue, { big, large, lanes }]}>
  <figcaption>
    {#if !large}
      <div class="top">
        <div class="helped"><h3>{title}</h3>{#if help}<Help about={title} text={help} />{/if}</div>
        <button class="zoom" onclick={() => (open = true)} aria-label={t(`Ampliar ${title}`, `Enlarge ${title}`)}><Icon name="expand" size={14} /></button>
      </div>
    {/if}
    {#if big && !lanes}
      <!-- The same blocks as the card on the overview, with what each one is using. -->
      <ul class="blocks">
        {#each readings as l (l.key)}
          <li style:--c={tone(l)}>
            <button class="item" aria-pressed={only === l.key} title={toggleLabel(l)} onclick={() => (only = only === l.key ? '' : l.key)}>
              <span class={['bar', { off: !shown.includes(l) }]}></span><span class="name">{l.name}</span> <span class="num value">{show(l.now)}</span>
            </button>
          </li>
        {/each}
      </ul>
    {:else if lanes && head}
      <p class="heads num"><span><strong>{show(head.now)}</strong>{#if head.name}{' '}<small>{head.name}</small>{/if}</span></p>
    {:else if !lanes}
      <p class="heads num">{#each heads as l (l.key)}<span><strong class={{ old: l.old }}>{show(l.now)}</strong>{#if readings.length > 1}{' '}<small>{l.name}</small>{/if}</span>{/each}</p>
    {/if}
  </figcaption>
  <div class="plot" bind:clientWidth={width}>
    <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
    <svg {width} height={H} role="img" aria-label="{title}: {readings.map((l) => `${l.name} ${show(l.now)}`).join(', ')}" tabindex="0" onpointerdown={point} onpointermove={point} onpointerleave={() => (hover = null)} onkeydown={key} onblur={() => (hover = null)}>
      <defs>
        <pattern id="{id}-dots" width="15" height="15" patternUnits="userSpaceOnUse"><circle cx="7.5" cy="7.5" r="0.75" class="speck" /></pattern>
        {#each readings as l, k (l.key)}<linearGradient id="{id}-{k}" x1="0" x2="0" y1="0" y2="1" style:--c={tone(l)}><stop offset="0" class={{ faint: l.color }} /><stop offset="1" class="end" /></linearGradient>{/each}
      </defs>
      <rect x={left} y={top} width={Math.max(0, width - left - right)} height={H - top - bottom} fill="url(#{id}-dots)" />
      {#if lanes}
        {#each lines as l, k (l.key)}
          <line class="grid" x1={left} x2={width - right} y1={y(0, k)} y2={y(0, k)} />
          <text class="name" x="0" y={y(0, k) - 4}>{l.name}</text>
          <text class="value" x={width} y={y(0, k) - 4} text-anchor="end">{show(active === null ? l.now : drawn(l)[active])}</text>
          {#if active !== null}<text class="tick" x={width} y={y(0, k) - 22} text-anchor="end">{range(l, active)}</text>{/if}
        {/each}
      {:else}
        {#each ticks as v}
          <line class="grid" x1={left} x2={width - right} y1={y(v)} y2={y(v)} />
          <text class="tick" x={left - 8} y={y(v) + 4} text-anchor="end">{tick(v)}</text>
        {/each}
      {/if}
      {#each times.at as at (at)}
        {const px = $derived(x((at - from) / step))}
        <text class="tick" x={px} y={H - 5} text-anchor={anchor(px)}>{clock(at)}</text>
      {/each}
      {#each readings.toReversed() as l (l.key)}
        {const k = $derived(readings.indexOf(l))}
        {#if shown.includes(l)}
          {const d = $derived(drawing(l, k))}
          <g style:--c={tone(l)}>
            {#if filled(l)}<path class="area" style:fill="url(#{id}-{k})" d={d.area} />{/if}
            <path d={d.path} />
            {#each d.dots as [cx, cy]}<circle {cx} {cy} r="2" />{/each}
          </g>
        {/if}
      {/each}
      {#if limit}
        {const v = $derived(limit.values.findLast((n) => n !== null))}
        <path class="limit" d={drawing(limit, 0).path} />
        {#if v !== undefined && v !== null}
          {const words = $derived(limit.now === null ? limit.name : `${limit.name} ${show(limit.now)}`)}
          {const w = $derived(words.length * 6.7 + 12)}
          <g class="chip"><rect x={width - right - w} y={Math.max(0, y(v) - 8)} width={w} height="16" rx="4" /><text x={width - right - w / 2} y={Math.max(0, y(v) - 8) + 12} text-anchor="middle">{words}</text></g>
        {/if}
      {/if}
      {#each flags as f}
        {const level = $derived(worst(f.list))}
        <g class={['flag', level]}><line x1={f.at} x2={f.at} y1={top} y2={H - bottom} /><circle cx={f.at} cy={top} r={level === 'info' ? 2.5 : 4} /></g>
      {/each}
      {#if active !== null}
        <line class="cross" x1={x(active)} x2={x(active)} y1={top} y2={H - bottom} />
        {#each shown as l (l.key)}
          {const v = $derived(drawn(l)[active])}
          {#if v !== null && v !== undefined}<circle cx={x(active)} cy={y(v, readings.indexOf(l))} r="4" style:--c={tone(l)} class="dot" />{/if}
        {/each}
      {/if}
    </svg>
    {#if active !== null}
      <div class="tip" role="status" style:left={x(active) < width / 2 ? `${x(active) + 12}px` : undefined} style:right={x(active) < width / 2 ? undefined : `${width - x(active) + 12}px`}>
        <p class="when">{moment(active)}</p>
        {#if !lanes}
          <ul>
            {#each shown.toSorted((a, b) => (drawn(b)[active] ?? -1) - (drawn(a)[active] ?? -1)) as l (l.key)}
              <li><i style:background={tone(l)}></i><span>{l.name}</span><b>{show(drawn(l)[active])}</b>{#if range(l, active)}<small>{range(l, active)}</small>{/if}</li>
            {/each}
          </ul>
        {/if}
        {#if flagged}<ul class="said">{#each flagged.list.slice(0, 4) as m}<li><i class={m.level}></i><span>{m.title}</span></li>{/each}</ul>{/if}
      </div>
    {/if}
  </div>
  {#if readings.length > 1 && !lanes && !big}
    <ul class="legend">
      {#each readings as l (l.key)}
        <li style:--c={tone(l)}>
          <button class={['item', { off: !shown.includes(l) }]} aria-pressed={only === l.key} title={toggleLabel(l)} onclick={() => (only = only === l.key ? '' : l.key)}>
            <svg class="key" width="16" height="8" aria-hidden="true"><line x1="0" x2="16" y1="4" y2="4" /><circle cx="8" cy="4" r="2.75" /></svg><span class="name">{l.name}</span> <span class={['num value', { old: l.old }]}>{show(l.now)}</span>
          </button>
        </li>
      {/each}
    </ul>
  {/if}
  {#if note}<p class="small muted">{note}</p>{/if}
</figure>

{#if open}
  <Dialog {title} wide onclose={() => (open = false)}>
    <Self {title} {unit} {lines} {from} {step} {max} {digits} {note} {hue} {marks} {big} {lanes} {head} large />
  </Dialog>
{/if}

<style>
  figure {
    display: grid;
    gap: 8px;
    align-content: start;
    grid-template-columns: minmax(0, 1fr);
    padding: 14px 16px 12px;
  }
  /* Not the ones of the partitions: here a tone says what is measured. */
  .use {
    --h1: var(--accent);
    --h2: var(--use-2);
  }
  .heat {
    --h1: var(--heat);
    --h2: var(--heat-2);
  }
  .memory {
    --h1: var(--memory);
    --h2: var(--memory-2);
  }
  .large {
    padding: 0;
    border: 0;
    box-shadow: none;
  }
  .top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    min-height: 26px;
  }
  h3 {
    font-weight: 540;
    color: var(--ink-2);
  }
  .big h3 {
    color: var(--ink);
    font-weight: 600;
  }
  .zoom {
    display: grid;
    place-items: center;
    width: 26px;
    height: 26px;
    margin-right: -6px;
    padding: 0;
    border: 0;
    border-radius: 6px;
    background: none;
    color: var(--ink-3);
    cursor: pointer;
  }
  .zoom:hover {
    background: var(--hover);
    color: var(--accent);
  }
  /* The line between two figures is cut off where one starts a row. */
  .heads {
    display: flex;
    flex-wrap: wrap;
    overflow: hidden;
  }
  .heads strong {
    font-size: 21px;
    line-height: 28px;
    font-weight: 595;
    letter-spacing: -0.6px;
    white-space: nowrap;
  }
  .old {
    color: var(--ink-3);
  }
  .heads small {
    font-size: 12px;
    font-weight: 500;
    color: var(--ink-2);
  }
  .heads span {
    margin: 0 29px 0 -15px;
    padding-left: 14px;
    border-left: 1px solid var(--line);
  }
  .legend {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 0 14px;
    font-size: 12.5px;
  }
  .item {
    display: flex;
    align-items: center;
    gap: 6px;
    min-height: 24px;
    padding: 0;
    border: 0;
    background: none;
    text-align: left;
    cursor: pointer;
  }
  .item .name {
    color: var(--ink-2);
  }
  .item:hover .name,
  .item[aria-pressed='true'] .name {
    color: var(--ink);
  }
  .legend .value {
    font: 500 12px/20px var(--mono);
  }
  .item.off {
    opacity: 0.45;
  }
  .key {
    flex: none;
    forced-color-adjust: none;
  }
  .key line {
    stroke: var(--c);
    stroke-width: 2;
  }
  .key circle {
    fill: var(--surface);
    stroke: var(--c);
    stroke-width: 1.75;
  }
  .blocks {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(112px, 1fr));
    gap: 16px 2px;
    margin-top: 8px;
  }
  .blocks .item {
    display: grid;
    gap: 0;
    width: 100%;
  }
  .bar {
    height: 4px;
    margin-bottom: 8px;
    background: var(--c);
    forced-color-adjust: none;
  }
  .bar.off {
    opacity: 0.35;
  }
  .blocks .name {
    padding-right: 12px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .blocks .value {
    font-size: 24px;
    line-height: 32px;
    font-weight: 595;
    letter-spacing: -0.6px;
  }
  .plot {
    container: plot / inline-size;
    position: relative;
    margin-top: 4px;
  }
  .plot > svg {
    display: block;
    touch-action: pan-y;
    border-radius: 4px;
  }
  .speck {
    fill: color-mix(in srgb, var(--h1) 18%, transparent);
  }
  path {
    fill: none;
    stroke: var(--c);
    stroke-width: 2;
    stroke-linejoin: round;
    stroke-linecap: round;
  }
  .area {
    stroke: none;
  }
  stop {
    stop-color: var(--c);
    stop-opacity: 0.4;
  }
  stop.faint {
    stop-opacity: 0.2;
  }
  stop.end {
    stop-opacity: 0.04;
  }
  g circle,
  .dot {
    fill: var(--c);
  }
  .limit {
    stroke: var(--ink-3);
    stroke-width: 1.25;
    stroke-dasharray: 6 4;
  }
  .chip rect {
    fill: var(--surface);
    stroke: var(--line-strong);
  }
  .chip text {
    font: 500 11px var(--mono);
    fill: var(--ink-2);
  }
  /* The same as the lines of the logs: most of what happens is normal. */
  .flag {
    --c: var(--ink-3);
  }
  .warn {
    --c: var(--warning);
  }
  .serious {
    --c: var(--critical);
  }
  .flag line {
    stroke: var(--c);
    stroke-dasharray: 3 3;
  }
  .flag.info line {
    stroke-opacity: 0.6;
  }
  .grid {
    stroke: var(--line);
  }
  .cross {
    stroke: var(--line-strong);
  }
  .dot {
    stroke: var(--surface);
    stroke-width: 2;
  }
  text {
    font-size: 13px;
    fill: var(--ink-2);
    font-variant-numeric: tabular-nums;
  }
  text.value {
    fill: var(--ink);
    font: 500 12px var(--mono);
  }
  .tick {
    fill: var(--ink-3);
    font: 400 11px var(--mono);
  }
  .tip {
    position: absolute;
    z-index: 2;
    top: 4px;
    width: max-content;
    max-width: min(300px, 50% - 12px);
    padding: 8px 10px;
    border: 1px solid var(--line-strong);
    border-radius: 8px;
    background: var(--surface);
    box-shadow: var(--shadow-over);
    font-size: 12px;
    line-height: 18px;
    pointer-events: none;
  }
  .when {
    font: 500 11.5px/18px var(--mono);
    color: var(--ink-2);
  }
  .tip li {
    display: flex;
    align-items: baseline;
    gap: 6px;
  }
  .tip li > span {
    flex: 1;
    overflow-wrap: anywhere;
  }
  .tip b {
    font: 500 12px/18px var(--mono);
    white-space: nowrap;
  }
  .tip small {
    font: 400 11px/18px var(--mono);
    color: var(--ink-3);
    white-space: nowrap;
  }
  .tip i {
    flex: none;
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: var(--c, var(--ink-3));
    forced-color-adjust: none;
  }
  @container plot (max-width: 480px) {
    /* There is not enough room alongside a point to fit a time and range. */
    .tip {
      left: 0 !important;
      right: 0 !important;
      margin-inline: auto;
      max-width: 100%;
    }
    .tip li {
      flex-wrap: wrap;
      row-gap: 0;
    }
    .tip li > span {
      min-width: 6ch;
    }
  }
  .said {
    margin-top: 6px;
    padding-top: 6px;
    border-top: 1px solid var(--line);
  }
  @media (pointer: coarse) {
    .zoom {
      width: 36px;
      height: 36px;
      margin: -5px -10px -5px 0;
    }
    .item {
      min-height: 32px;
    }
  }
</style>
