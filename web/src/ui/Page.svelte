<script lang="ts">
  import type { Snippet } from 'svelte'
  import { t } from '../lib/i18n.svelte'
  import Fins from './Fins.svelte'
  import Help from './Help.svelte'
  import Icon, { type IconName } from './Icon.svelte'
  let { title, icon, lead = '', help = '', actions, tabs = [], children }: { title: string; icon: IconName; /** How things are now. What the page is for goes in the help. */ lead?: string; help?: string; actions?: Snippet; /** The parts of the page, each with its address. */ tabs?: { name: string; href: string; here: boolean }[]; children: Snippet } = $props()
</script>

<svelte:head><title>{title} · Cefiro GPU Manager</title></svelte:head>
<header class={{ tabbed: tabs.length }}>
  <Fins rings={!actions} beside={!!lead} />
  <span class="tile"><Icon name={icon} size={20} /></span>
  <div class="words">
    <div class="helped"><h1>{title}</h1>{#if help}<Help about={title} text={help} />{/if}</div>
    {#if lead}<p class="lead">{lead}</p>{/if}
  </div>
  {#if actions}<div class="row actions">{@render actions()}</div>{/if}
</header>
{#if tabs.length}
  <nav class="tabs" aria-label={t(`Partes de ${title}`, `Parts of ${title}`)}>
    {#each tabs as x (x.href)}<a href={x.href} aria-current={x.here ? 'page' : undefined}>{x.name}</a>{/each}
  </nav>
{/if}
<div class="stack">{@render children()}</div>

<style>
  header {
    position: relative;
    isolation: isolate;
    display: grid;
    grid-template-columns: 40px minmax(0, 1fr) auto;
    align-items: center;
    align-content: start;
    gap: 4px 16px;
    min-height: 92px;
    margin-bottom: 20px;
    padding: 20px 0;
    border-bottom: 1px solid var(--line);
  }
  /* Its parts carry the line. */
  .tabbed {
    margin-bottom: 0;
    border-bottom: 0;
  }
  .tabs {
    display: flex;
    gap: 4px 24px;
    margin: 0 0 20px;
    border-bottom: 1px solid var(--line);
    overflow-x: auto;
    scrollbar-width: none;
  }
  .tabs a {
    flex: none;
    margin-bottom: -1px;
    padding: 10px 2px;
    border-bottom: 2px solid transparent;
    color: var(--ink-2);
    font-weight: 540;
    text-decoration: none;
  }
  .tabs a:hover {
    color: var(--accent);
  }
  .tabs a[aria-current] {
    border-color: var(--accent);
    color: var(--accent);
  }
  .tabs a:focus-visible {
    outline-offset: -2px;
  }
  .tile {
    display: grid;
    place-items: center;
    align-self: start;
    width: 40px;
    height: 40px;
    border-radius: 10px;
    background: var(--accent);
    color: var(--on-accent);
  }
  .words {
    display: grid;
    gap: 4px;
  }
  h1 {
    padding: 4px 0;
  }
  .actions {
    justify-content: end;
  }
  .actions:not(:has(*)) {
    display: none;
  }
  @container page (max-width: 760px) {
    header {
      min-height: 0;
      margin-bottom: 16px;
      padding: 12px 0 16px;
      grid-template-columns: 36px minmax(0, 1fr);
      gap: 12px;
    }
    .tile {
      width: 36px;
      height: 36px;
    }
    h1 {
      padding: 2px 0;
      font-size: 22px;
    }
    /* The sentence and the buttons take the whole width, not what the icon leaves. */
    .words {
      display: contents;
    }
    .lead,
    .actions {
      grid-column: 1 / -1;
    }
    .actions {
      justify-content: start;
    }
  }
</style>
