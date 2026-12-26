<script lang="ts">
  import { num } from '../lib/format'
  import { t } from '../lib/i18n.svelte'
  import type { Segment } from '../lib/vf'

  // The card drawn to scale: every block is as wide as its share. With onmove,
  // the edges between blocks can be dragged.
  let {
    segments,
    label,
    height = 68,
    legend = false,
    step = 1,
    gib,
    bounds,
    onmove,
  }: {
    segments: Segment[]
    label: string
    height?: number
    /** On the overview there is no table to identify narrow partitions. */
    legend?: boolean
    step?: number
    bounds?: (i: number) => { value: number; min: number; max: number }
    /** What the whole strip measures, to draw a ruler under it. With 0 its place stays empty. */
    gib?: number
    /** The edge after segment i moved by delta units. */
    onmove?: (i: number, delta: number) => number | void
  } = $props()

  let width = $state(1)
  const total = $derived(segments.reduce((a, s) => a + s.size, 0) || 1)
  // Keep the drawing to scale. When labels no longer fit, put them all in
  // the same order underneath so touch users need no hover to read them.
  const compact = $derived(legend && width > 1 && segments.some((s) => (s.size / total) * width < Math.max(88, 24 + 7.5 * Math.max(s.title.length, s.detail.length))))
  let drag: { i: number; x: number; done: number } | null = null
  /** One mark per GiB, and a number every so many. */
  const every = $derived(!gib || gib <= 12 ? 2 : gib <= 26 ? 4 : 8)
  const marks = $derived(gib ? Array.from({ length: Math.floor(gib) + 1 }, (_, n) => n) : [])

  function down(e: PointerEvent, i: number) {
    if (e.pointerType === 'mouse' && e.button !== 0) return
    ;(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId)
    drag = { i, x: e.clientX, done: 0 }
  }
  function move(e: PointerEvent) {
    if (!drag || !onmove || width <= 0) return
    const units = Math.round((((e.clientX - drag.x) / width) * total) / step) * step
    if (units === drag.done) return
    const applied = onmove(drag.i, units - drag.done)
    drag.done += typeof applied === 'number' ? applied : units - drag.done
  }
  function key(e: KeyboardEvent, i: number) {
    const d = { ArrowLeft: -1, ArrowRight: 1, PageDown: -4, PageUp: 4 }[e.key]
    if (!d || !onmove) return
    e.preventDefault()
    onmove(i, d * step)
  }
  const said = (s: Segment) => `${s.title}: ${s.detail}${s.load === undefined ? '' : `, ${t('uso', 'load')} ${num(s.load)} %`}`
</script>

<div>
  <div class={["strip", { compact }]} role="group" aria-label={label} bind:clientWidth={width} style:height="{compact ? 32 : height}px">
    {#each segments as s, i (s.key)}
      {const px = $derived((s.size / total) * width)}
      <div class={["seg", s.rest && "rest"]} style:flex-grow={s.size} style:--c={s.color} title={said(s)}>
        {#if s.load !== undefined}<span class="load" style:clip-path="inset({100 - Math.min(s.load, 100)}% 0 0)"></span>{/if}
        {#if !compact && px > 76}
          <span class="title" aria-hidden="true">{s.title}</span>
          {#if height > 44}<span class="detail num" aria-hidden="true">{s.detail}</span>
          {:else if px > 144}<span class="share num" aria-hidden="true">{s.detail}</span>{/if}
          {#if s.load !== undefined && height > 80}<span class="now num" aria-hidden="true">{num(s.load)} %</span>{/if}
        {:else if px > 17 && !s.rest}
          <span class="title short num" aria-hidden="true">{s.key}</span>
        {/if}
        <span class="visually-hidden">{said(s)}</span>
        {#if onmove && i < segments.length - 1}
          <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
          <span
            class="edge"
            role="separator"
            tabindex="0"
            aria-orientation="vertical"
            aria-valuemin={bounds?.(i).min ?? 0}
            aria-valuemax={bounds?.(i).max ?? total}
            aria-valuenow={bounds?.(i).value ?? s.size}
            aria-valuetext={s.detail}
            aria-label={t(`Mover el borde derecho de ${s.title}`, `Move the right edge of ${s.title}`)}
            onpointerdown={(e) => down(e, i)}
            onpointermove={move}
            onpointerup={() => (drag = null)}
            onpointercancel={() => (drag = null)}
            onkeydown={(e) => key(e, i)}
          ></span>
        {/if}
      </div>
    {/each}
  </div>
  {#if gib !== undefined}
    <div class="ruler" aria-hidden="true">
      {#each marks as n (n)}
        <span class={{ long: n % every === 0 }} style:left="{(n / gib) * 100}%"></span>
        {#if n % every === 0 && (1 - n / gib) * width > 80}<b class={{ first: !n }} style:left="{(n / gib) * 100}%">{n}</b>{/if}
      {/each}
      {#if gib}<b class="last">{num(gib, Number.isInteger(gib) ? 0 : 1)} GiB</b>{/if}
    </div>
  {/if}
  {#if compact}
    <ul class="legend small" aria-hidden="true">
      {#each segments as s (s.key)}
        <li style:--c={s.color}>
          <span class="key num">{s.rest ? '' : s.key}</span>
          <span>{s.title}</span>
          <span class="muted num">{s.detail}</span>
          <span class="num">{s.load === undefined ? '–' : `${num(s.load)} %`}</span>
        </li>
      {/each}
    </ul>
  {/if}
</div>

<style>
  .legend {
    display: grid;
    gap: 6px 24px;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 300px), 1fr));
    margin-top: 8px;
  }
  .legend li {
    display: grid;
    grid-template-columns: 24px minmax(0, 1fr) auto 48px;
    align-items: baseline;
    gap: 8px;
  }
  .legend .muted {
    max-width: 13ch;
    text-align: right;
  }
  .legend li > :last-child {
    text-align: right;
  }
  .legend .key {
    align-self: stretch;
    text-align: center;
    border-left: 3px solid var(--c);
    border-radius: 3px;
    background: color-mix(in srgb, var(--c) 14%, var(--surface));
    forced-color-adjust: none;
  }
  .strip {
    display: flex;
    gap: 2px;
  }
  .seg {
    position: relative;
    flex: 1 1 0;
    min-width: 3px;
    display: flex;
    flex-direction: column;
    padding: 8px 0;
    background: color-mix(in srgb, var(--c) 14%, var(--surface));
    border-top: 4px solid var(--c);
    forced-color-adjust: none;
  }
  .compact .seg {
    padding: 4px 0;
  }
  .seg:has(.share) {
    flex-direction: row;
    justify-content: space-between;
  }
  .share {
    position: relative;
    padding-right: 12px;
    font-size: 13px;
    white-space: nowrap;
  }
  .seg:first-child {
    border-radius: 8px 0 0 8px;
  }
  .seg:last-child {
    border-radius: 0 8px 8px 0;
  }
  .seg:only-child {
    border-radius: 8px;
  }
  .rest {
    background: repeating-linear-gradient(135deg, var(--sunken) 0 5px, var(--surface) 5px 8px);
  }
  /* It fills up from the bottom with what its owner is asking of the GPU. */
  .load {
    position: absolute;
    inset: 0;
    border-bottom-left-radius: inherit;
    border-bottom-right-radius: inherit;
    background: color-mix(in srgb, var(--c) 20%, transparent);
    transition: clip-path 500ms var(--ease);
  }
  .title,
  .detail,
  .now {
    position: relative;
    padding: 0 12px;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    line-height: 20px;
  }
  .title {
    font-weight: 560;
  }
  .detail,
  .now,
  .short {
    font-size: 13px;
  }
  .now {
    margin-top: auto;
  }
  .short {
    padding: 0;
    text-align: center;
  }
  .edge {
    position: absolute;
    z-index: 1;
    top: -4px;
    bottom: 0;
    right: -13px;
    width: 24px;
    cursor: ew-resize;
    touch-action: none;
  }
  .edge::after {
    content: '';
    position: absolute;
    top: 50%;
    left: 50%;
    width: 8px;
    height: 28px;
    translate: -50% -50%;
    border-radius: 4px;
    border: 2px solid var(--surface);
    background: var(--accent);
    transition: background-color 150ms var(--ease);
  }
  .edge:hover::after,
  .edge:focus-visible::after {
    background: var(--accent-strong);
  }
  .ruler {
    position: relative;
    height: 28px;
    margin-top: 4px;
    color: var(--ink-3);
  }
  .ruler span {
    position: absolute;
    top: 0;
    width: 1px;
    height: 4px;
    background: var(--line-strong);
  }
  .ruler .long {
    height: 8px;
  }
  .ruler b {
    position: absolute;
    top: 12px;
    translate: -50% 0;
    font: 400 12px/16px var(--mono);
    font-variant-numeric: tabular-nums;
  }
  .ruler .first {
    translate: 0 0;
  }
  .ruler .last {
    right: 0;
    translate: 0 0;
  }
</style>
