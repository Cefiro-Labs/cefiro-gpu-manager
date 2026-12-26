<script lang="ts">
  import { curve, join, soften, stretches, type Values } from '../lib/curve'

  let { values, first, heat = false }: { values?: Values; first: number; heat?: boolean } = $props()
  const id = $props.id()

  // Same gaps and smoothing as the five-minute chart in Monitor. Each line shows
  // its own range. Leave single points out rather than suggesting a trend.
  const paths = $derived.by(() => {
    if (!values || values.length < 2) return []
    const { mean } = soften(join(values, 2), Math.max(1, Math.round(values.length / 100)))
    const known = mean.filter((v) => v !== null)
    if (!known.length) return []
    const low = Math.min(...known)
    const high = Math.max(...known)
    const range = Math.max(high - low, 1)
    const parts = stretches(mean, Math.max(1, Math.floor(mean.length / 50)), first,
      (i, v) => [100 * i / (mean.length - 1), 18 - 26 * (v - (low + high) / 2) / range])
    return parts.filter((p) => p.length > 1).map((p) => {
      const line = curve(p)
      return { line, area: `${line}L${p.at(-1)![0]} 36L${p[0]![0]} 36Z` }
    })
  })
</script>

{#if paths.length}
  <svg class={['trend', { heat }]} viewBox="0 0 100 36" preserveAspectRatio="none" aria-hidden="true">
    <defs>
      <linearGradient id={id} x2="0" y2="1">
        <stop stop-color="currentColor" stop-opacity=".17" />
        <stop offset="1" stop-color="currentColor" stop-opacity="0" />
      </linearGradient>
    </defs>
    {#each paths as p}
      <path d={p.area} fill="url(#{id})" />
      <path d={p.line} stroke="currentColor" stroke-width="1.6" fill="none" vector-effect="non-scaling-stroke" />
    {/each}
  </svg>
{/if}

<style>
  svg {
    flex: 0 1 43%;
    min-width: 0;
    max-width: 140px;
    height: 36px;
    color: var(--accent);
  }
  .heat {
    color: var(--heat);
  }
</style>
