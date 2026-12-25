<script lang="ts">
  // A small question mark that says more, only to whoever asks. What goes in it can be missed
  // without harm: what is lost, what is in use and what to do are said in sight.
  import type { Snippet } from 'svelte'
  import { t } from '../lib/i18n.svelte'
  import Icon from './Icon.svelte'

  let { about, text = '', children }: { /** What it explains, for those who do not see where it is. */ about: string; text?: string; children?: Snippet } = $props()
  const id = $props.id()
  let button: HTMLButtonElement
  let box: HTMLDivElement
  let open = $state(false)
  let placed = $state(false)

  /** Next to the button, inside the window: under it if it fits, or else
      where there is more room. */
  function place() {
    box.style.maxHeight = ''
    const [b, w, h] = [button.getBoundingClientRect(), box.offsetWidth, box.offsetHeight]
    if (b.bottom < 0 || b.top > innerHeight) return box.hidePopover()
    const left = Math.max(8, Math.min(b.left - 16, innerWidth - w - 8))
    const [under, over] = [innerHeight - b.bottom - 16, b.top - 16]
    const below = h <= under || under >= over
    const room = below ? under : over
    box.style.left = `${left}px`
    box.style.top = `${below ? b.bottom + 8 : b.top - 8 - Math.min(h, over)}px`
    box.style.maxHeight = `${Math.max(room, 60)}px`
    placed = true
  }
  function onScroll(e: Event) {
    if (e.target instanceof Node && box.contains(e.target)) return
    place()
  }
  $effect(() => {
    if (!open) return
    addEventListener('scroll', onScroll, { capture: true, passive: true })
    addEventListener('resize', place)
    return () => {
      removeEventListener('scroll', onScroll, { capture: true })
      removeEventListener('resize', place)
    }
  })
</script>

<span class="help">
  <button type="button" bind:this={button} popovertarget={id} aria-label={t(`Ayuda: ${about}`, `Help: ${about}`)}><Icon name="help" size={18} /></button>
  <div
    {id}
    popover="auto"
    role="note"
    aria-label={about}
    bind:this={box}
    class={{ placed }}
    onbeforetoggle={(e) => e.newState === 'open' && (placed = false)}
    ontoggle={(e) => {
      open = e.newState === 'open'
      if (open) place()
    }}
  >
    {#if text}<p>{text}</p>{/if}
    {@render children?.()}
  </div>
</span>

<style>
  .help {
    display: inline-flex;
    flex: none;
    vertical-align: -4px;
  }
  button {
    position: relative;
    display: grid;
    place-items: center;
    width: 20px;
    height: 20px;
    padding: 0;
    border: 0;
    border-radius: 50%;
    background: none;
    color: var(--ink-3);
    cursor: pointer;
    transition: color 150ms var(--ease);
  }
  /* The mark is small; what can be pressed is not. */
  button::after {
    content: '';
    position: absolute;
    inset: -6px;
    border-radius: 50%;
  }
  button:hover,
  button:has(+ :popover-open) {
    color: var(--accent);
  }
  div {
    position: fixed;
    inset: auto;
    width: max-content;
    max-width: min(380px, calc(100vw - 16px));
    max-height: calc(100dvh - 16px);
    margin: 0;
    padding: 12px 16px;
    overflow-y: auto;
    border: 1px solid var(--line-strong);
    border-radius: 10px;
    background: var(--surface);
    color: var(--ink-2);
    box-shadow: var(--shadow-over);
    font: 400 13px/20px var(--sans);
    letter-spacing: 0;
    text-align: left;
    text-transform: none;
    white-space: normal;
    opacity: 0;
  }
  div:popover-open {
    display: grid;
    gap: 8px;
  }
  .placed {
    opacity: 1;
  }
  p {
    white-space: pre-line;
  }
  div :global(strong) {
    color: var(--ink);
  }
  div :global(ul) {
    display: grid;
    gap: 4px;
  }
  @media (pointer: coarse) {
    button::after {
      inset: -12px;
    }
  }
</style>
