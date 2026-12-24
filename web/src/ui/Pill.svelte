<script lang="ts">
  import type { Snippet } from 'svelte'
  let { tone = 'plain', children }: { tone?: 'plain' | 'good' | 'warn' | 'bad' | 'accent'; children: Snippet } = $props()
</script>

<span class={tone}>{@render children()}</span>

<style>
  span {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    min-height: 20px;
    padding: 1px 8px;
    border: 1px solid var(--line);
    border-radius: 16px;
    background: var(--sunken);
    color: var(--ink-2);
    font-size: 12px;
    line-height: 16px;
    font-weight: 500;
    white-space: nowrap;
  }
  /* A state carries a dot, unless it already has a drawing. */
  :is(.good, .warn, .bad):not(:has(:global(svg)))::before {
    content: '';
    flex: none;
    width: 6px;
    height: 6px;
    border-radius: 50%;
    background: currentColor;
    forced-color-adjust: none;
  }
  .good {
    border-color: var(--good-line);
    background: var(--good-soft);
    color: var(--good-ink);
  }
  .warn {
    border-color: var(--warning-line);
    background: var(--warning-soft);
    color: var(--warning-ink);
  }
  .bad {
    border-color: var(--critical-line);
    background: var(--critical-soft);
    color: var(--critical-ink);
  }
  .accent {
    border-color: color-mix(in srgb, var(--accent) 34%, transparent);
    background: var(--accent-soft);
    color: var(--accent);
  }
</style>
