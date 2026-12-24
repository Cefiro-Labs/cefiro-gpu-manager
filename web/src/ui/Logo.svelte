<script lang="ts">
  /** The mark of the family, a C on a tile, with what this product does inside: a card split in parts. */
  let { size = 32, name = true }: { size?: number; /** Without it, only the tile. */ name?: boolean } = $props()
</script>

<span class="logo" style:--size="{size}px">
  <svg viewBox="0 0 32 32" fill="none" aria-hidden="true">
    <rect width="32" height="32" rx="9" fill="var(--mark)" />
    <path d="M22.5 10a8.5 8.5 0 1 0 0 12" stroke="#fff" stroke-width="3.5" stroke-linecap="round" />
    <path d="M15.8 13.2h2.6q1.2 0 1.2 1.2v3.2q0 1.2-1.2 1.2h-2.6q-1.2 0-1.2-1.2v-3.2q0-1.2 1.2-1.2zM22.2 14.4v3.2M25.9 14.4v3.2" fill="var(--mark-part)" stroke="none" />
    <path d="M22.2 14.4v3.2M25.9 14.4v3.2" stroke="var(--mark-part)" stroke-width="2.4" stroke-linecap="round" />
  </svg>
  {#if name}<span class="name"><b>Cefiro</b> <span>GPU Manager</span></span>{/if}
</span>

<style>
  .logo {
    display: flex;
    align-items: center;
    gap: calc(var(--size) * 0.32);
  }
  svg {
    flex: none;
    width: var(--size);
    height: var(--size);
    forced-color-adjust: none;
  }
  .name {
    display: grid;
    white-space: nowrap;
    letter-spacing: -0.15px;
    word-spacing: 0.06em;
  }
  b {
    color: var(--ink);
    font-size: calc(var(--size) * 0.5);
    line-height: calc(var(--size) * 0.56);
    font-weight: 650;
  }
  .name span {
    color: var(--accent);
    font-size: calc(var(--size) * 0.41);
    line-height: calc(var(--size) * 0.5);
    font-weight: 550;
  }
</style>
