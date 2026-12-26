<script lang="ts">
  import { onMount, type Snippet } from 'svelte'
  import { app } from '../lib/app.svelte'
  import { t } from '../lib/i18n.svelte'
  import Icon from './Icon.svelte'

  let { title, context = '', wide = false, onclose, children, footer }: { title: string; context?: string; wide?: boolean; onclose: () => void; children: Snippet; footer?: Snippet } = $props()
  let el: HTMLDialogElement
  onMount(() => {
    // The focus goes back to what opened it. By now that may be disabled, or be
    // part of the dialog that this one follows.
    const at = document.activeElement
    const from = at && at !== document.body && !at.closest('dialog') ? at : app.from
    el.showModal()
    return () => {
      if (el.open) el.close()
      queueMicrotask(() => {
        if (!app.plan && !app.openJob) {
          if (from instanceof HTMLElement && from.isConnected) from.focus({ preventScroll: true })
          app.from = null
        }
      })
    }
  })
</script>

<dialog
  bind:this={el}
  class={{ wide }}
  aria-label={title}
  oncancel={(e) => {
    e.preventDefault()
    onclose()
  }}
>
  <header>
    <div>
      <h2>{title}</h2>
      {#if context}<p class="mono muted">{context}</p>{/if}
    </div>
    <button class="btn quiet small" onclick={onclose} aria-label={t('Cerrar', 'Close')}><Icon name="close" /></button>
  </header>
  <div class="body">{@render children()}</div>
  {#if footer}<footer>{@render footer()}</footer>{/if}
</dialog>

<style>
  dialog {
    width: min(800px, calc(100vw - 24px));
    max-height: min(900px, calc(100dvh - 24px));
    padding: 0;
    border: 1px solid var(--line);
    border-radius: 14px;
    background: var(--surface);
    color: var(--ink);
    box-shadow: var(--shadow-over);
    overflow: hidden;
  }
  .wide {
    width: min(1200px, calc(100vw - 24px));
  }
  dialog[open] {
    display: grid;
    grid-template-rows: auto minmax(0, 1fr) auto;
    animation: rise 200ms var(--ease);
  }
  @keyframes rise {
    from {
      opacity: 0;
      transform: translateY(8px);
    }
  }
  dialog::backdrop {
    background: rgb(21 18 32 / 0.5);
  }
  header {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 12px;
    padding: 12px 12px 12px 24px;
    border-bottom: 1px solid var(--line);
  }
  header > div {
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .body {
    padding: 24px;
    overflow-y: auto;
    display: grid;
    gap: 24px;
    align-content: start;
    grid-template-columns: minmax(0, 1fr);
  }
  footer {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    align-items: center;
    gap: 8px;
    padding: 14px 24px;
    border-top: 1px solid var(--line);
    background: var(--sunken);
  }
  @media (max-width: 640px) {
    header {
      padding-left: 16px;
    }
    .body {
      padding: 16px;
    }
    footer {
      padding: 12px 16px;
    }
    footer > :global(.btn) {
      flex: 1 1 auto;
    }
  }
</style>
