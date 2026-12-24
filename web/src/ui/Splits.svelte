<script lang="ts">
  // Ready-made splits, each drawn to scale. What it is for, for whoever asks.
  import { mib } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { Preset } from '../lib/types'
  import { vfColor } from '../lib/vf'
  import Help from './Help.svelte'
  import Pill from './Pill.svelte'

  interface Props {
    presets: Preset[]
    /** MiB that can be shared out */
    total: number
    picked: string
    onpick: (p: Preset) => void
    name?: string
    /** The ones to start from, when they are only a step of something else. The rest wait behind a button. */
    first?: string[]
  }
  let { presets, total, picked, onpick, name = 'split', first }: Props = $props()
  let all = $state(false)
  const main = $derived(first ? presets.filter((p) => first.includes(p.id) || p.id === picked) : presets)
  const shown = $derived(all || !main.length ? presets : main)
  const used = (p: Preset) => p.config.vfs.reduce((a, v) => a + v.vramMib, 0)
  /** "8 GiB + 2 × 3.5 GiB" */
  function parts(p: Preset): string {
    const out: { n: number; mib: number }[] = []
    for (const v of p.config.vfs) {
      const last = out.at(-1)
      if (last?.mib === v.vramMib) last.n++
      else out.push({ n: 1, mib: v.vramMib })
    }
    return out.map((x) => (x.n > 1 ? `${x.n} × ` : '') + mib(x.mib)).join(' + ')
  }
</script>

<div class="splits" role="radiogroup" aria-label={t('Repartos de ejemplo', 'Example splits')}>
  {#each shown as p (p.id)}
    <div class={{ split: true, on: picked === p.id }}>
      <label>
        <span class="row"><input type="radio" {name} value={p.id} checked={picked === p.id} onchange={() => onpick(p)} /><strong>{tx(p.title)}</strong>{#if p.id === 'expected'}<Pill tone="accent">{t('El de tus VM', 'For your VMs')}</Pill>{/if}</span>
        <span class="bar" aria-hidden="true">
          {#each p.config.vfs as v, i}<i style:flex={v.vramMib} style:background={vfColor(i + 1)}></i>{/each}
          <i style:flex={Math.max(total - used(p), total / 100)} class="host"></i>
        </span>
        <span class="small num">{parts(p)}<span class="muted">{', '}host {mib(total - used(p))}</span></span>
        {#if tx(p.note)}<span class="small">{tx(p.note)}</span>{/if}
      </label>
      <Help about={tx(p.title)} text={tx(p.body)} />
    </div>
  {/each}
</div>
{#if shown.length < presets.length}
  <button type="button" class="link small rest" onclick={() => (all = true)}>{presets.length - shown.length === 1 ? t('Ver otro reparto', 'See another split') : t(`Ver otros ${presets.length - shown.length} repartos`, `See ${presets.length - shown.length} more splits`)}</button>
{/if}

<style>
  .splits {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(100%, 296px), 1fr));
    gap: 12px;
  }
  .split {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    border: 1px solid var(--line);
    border-radius: 10px;
    transition: border-color 150ms var(--ease);
  }
  /* The whole card chooses, except for its question mark. */
  label {
    grid-area: 1 / 1 / 2 / 3;
    display: grid;
    align-content: start;
    gap: 8px;
    padding: 12px 14px;
    cursor: pointer;
  }
  label .row {
    padding-right: 28px;
  }
  .split > :global(.help) {
    grid-area: 1 / 2;
    align-self: start;
    margin: 12px 14px 0 0;
  }
  .split:hover {
    border-color: var(--line-strong);
  }
  .on,
  .on:hover {
    border-color: var(--accent);
    background: var(--accent-soft);
  }
  .bar {
    display: flex;
    gap: 2px;
    height: 12px;
    forced-color-adjust: none;
  }
  .host {
    background: color-mix(in srgb, var(--c0) 40%, transparent);
  }
  .rest {
    margin-top: 12px;
  }
  .bar i {
    min-width: 2px;
    border-radius: 3px;
  }
</style>
