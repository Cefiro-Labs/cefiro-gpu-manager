<script lang="ts">
  import Icon from './Icon.svelte'

  /** The one way to say how something is: the same drawing wherever it appears.
   * What only informs stays grey, so that the rest is what stands out. */
  let { level, label }: { level: 'ok' | 'info' | 'warn' | 'danger' | 'fail'; /** For those who do not see it, when no text next to it says the same. */ label?: string } = $props()
</script>

<span data-level={level} role={label ? 'img' : undefined} aria-label={label}><Icon name={level === 'danger' ? 'warn' : level} /></span>

<style>
  /* As tall as a line of text, so it sits on the first one. */
  span {
    display: grid;
    place-items: center;
    flex: none;
    width: 16px;
    height: 20px;
    color: var(--ink-3);
  }
  [data-level='ok'] {
    color: var(--good-ink);
  }
  [data-level='warn'] {
    color: var(--warning-ink);
  }
  :is([data-level='danger'], [data-level='fail']) {
    color: var(--critical-ink);
  }
</style>
