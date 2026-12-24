<script lang="ts">
  import type { Snippet } from 'svelte'
  import Help from './Help.svelte'
  import Mark from './Mark.svelte'

  let { level = 'info', title = '', help = '', children }: { level?: 'info' | 'ok' | 'warn' | 'danger' | 'block'; title?: string; /** Why, for whoever asks. What happens and what to do are said in sight. */ help?: string; children?: Snippet } = $props()
</script>

<div class="notice {level}" role={level === 'danger' || level === 'block' ? 'alert' : undefined}>
  <Mark level={level === 'block' ? 'fail' : level} />
  <div>
    {#if title}{#if help}<div class="helped"><strong>{title}</strong><Help about={title} text={help} /></div>{:else}<strong>{title}</strong>{/if}{/if}
    {@render children?.()}
  </div>
</div>

<style>
  /* What only informs is grey, so that a warning is seen first. */
  .notice {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 12px;
    padding: 12px 16px;
    border: 1px solid var(--line);
    border-radius: 10px;
    background: var(--sunken);
  }
  .notice > div {
    display: grid;
    gap: 4px;
    max-width: 96ch;
  }
  :is(.info, .ok) :global(:is(p, li)) {
    color: var(--ink-2);
  }
  :is(.info, .ok) :global(p strong) {
    color: var(--ink);
  }
  .ok {
    border-color: var(--good-line);
    background: var(--good-soft);
  }
  .warn {
    border-color: var(--warning-line);
    background: var(--warning-soft);
  }
  .danger,
  .block {
    border-color: var(--critical-line);
    background: var(--critical-soft);
  }
</style>
