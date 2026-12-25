<script lang="ts">
  import { num } from '../lib/format'
  import { t } from '../lib/i18n.svelte'
  import type { FanPoint } from '../lib/types'

  let { points = $bindable(), now, disabled = false }: { points: FanPoint[]; now?: number; disabled?: boolean } = $props()
  let width = $state(640)
  /** Drawn at its real size: on a phone the points are as big as on a screen. */
  const W = $derived(Math.max(width, 240))
  const H = 230
  const L = 44
  const B = 26
  const lo = 25
  const hi = 100
  const x = (c: number) => L + ((c - lo) / (hi - lo)) * (W - L - 16)
  const y = (p: number) => 10 + (1 - p / 100) * (H - 10 - B)
  let svg = $state<SVGSVGElement>()
  let drag = -1

  /** Temperatures must rise and speeds must not fall from one point to the next. */
  function put(i: number, c: number, p: number) {
    const a = points[i - 1]
    const b = points[i + 1]
    const q = points[i]
    if (!q) return
    q.tempC = Math.round(Math.min((b?.tempC ?? hi + 1) - 1, Math.max((a?.tempC ?? lo - 1) + 1, c)))
    q.percent = Math.round(Math.min(b?.percent ?? 100, Math.max(a?.percent ?? 0, p)))
  }
  function at(e: PointerEvent) {
    const r = svg?.getBoundingClientRect() ?? { left: 0, top: 0, width: W, height: H }
    return [((e.clientX - r.left) / r.width) * W, ((e.clientY - r.top) / r.height) * H] as const
  }
  /** Takes the nearest point: a finger does not hit the exact one. */
  function take(e: PointerEvent) {
    if (disabled || !svg || (e.pointerType === 'mouse' && e.button !== 0)) return
    const [a, b] = at(e)
    const far = points.map((p) => Math.hypot(x(p.tempC) - a, y(p.percent) - b))
    const least = Math.min(...far)
    if (least > 26) return
    drag = far.indexOf(least)
    svg.setPointerCapture(e.pointerId)
  }
  function move(e: PointerEvent) {
    if (drag < 0) return
    const [a, b] = at(e)
    put(drag, lo + ((a - L) / (W - L - 16)) * (hi - lo), (1 - (b - 10) / (H - 10 - B)) * 100)
  }
  function key(e: KeyboardEvent, i: number) {
    const d = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, 1], ArrowDown: [0, -1] }[e.key]
    const q = points[i]
    if (!d || !q || disabled) return
    e.preventDefault()
    put(i, q.tempC + (d[0] ?? 0), q.percent + (d[1] ?? 0))
  }
  const line = $derived(points.length ? `M${x(lo)} ${y(points[0]?.percent ?? 0)}` + points.map((p) => `L${x(p.tempC)} ${y(p.percent)}`).join('') + `L${x(hi)} ${y(points.at(-1)?.percent ?? 0)}` : '')
</script>

<div bind:clientWidth={width}>
<svg bind:this={svg} viewBox="0 0 {W} {H}" height={H} role="group" aria-label={t('Curva del ventilador', 'Fan curve')} onpointerdown={take} onpointermove={move} onpointerup={() => (drag = -1)} onpointercancel={() => (drag = -1)}>
  {#each [0, 25, 50, 75, 100] as p}
    <line class="grid" x1={L} x2={W - 16} y1={y(p)} y2={y(p)} /><text x={L - 8} y={y(p) + 4} text-anchor="end">{p} %</text>
  {/each}
  {#each [30, 40, 50, 60, 70, 80, 90, 100] as c}<text x={x(c)} y={H - 6} text-anchor="middle">{c}°</text>{/each}
  {#if now !== undefined}
    {const nx = $derived(x(Math.min(hi, Math.max(lo, now))))}
    <line class="now" x1={nx} x2={nx} y1={10} y2={H - B} />
    <text x={now > 75 ? nx - 5 : nx + 5} y={20} text-anchor={now > 75 ? 'end' : 'start'}>{t('ahora', 'now')} {num(now)} °C</text>
  {/if}
  <path d={line} />
  {#each points as p, i (i)}
    <circle
      cx={x(p.tempC)}
      cy={y(p.percent)}
      r="8"
      role="slider"
      tabindex={disabled ? -1 : 0}
      aria-label={t(`Punto ${i + 1}`, `Point ${i + 1}`)}
      aria-valuenow={p.percent}
      aria-valuetext="{p.tempC} °C, {p.percent} %"
      onkeydown={(e) => key(e, i)}
    />
  {/each}
</svg>
</div>

<style>
  div {
    max-width: 720px;
  }
  svg {
    display: block;
    width: 100%;
    touch-action: none;
  }
  .grid {
    stroke: var(--line);
  }
  .now {
    stroke: var(--ink-3);
    stroke-dasharray: 4 4;
  }
  text {
    fill: var(--ink-3);
    font: 400 12px var(--mono);
  }
  path {
    fill: none;
    stroke: var(--accent);
    stroke-width: 2;
  }
  circle {
    fill: var(--accent);
    stroke: var(--surface);
    stroke-width: 3;
    cursor: grab;
  }
</style>
