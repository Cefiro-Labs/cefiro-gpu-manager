<script lang="ts">
  import type { Snippet } from 'svelte'
  import { t } from '../lib/i18n.svelte'
  import Fins from './Fins.svelte'
  import Help from './Help.svelte'
  import Icon, { type IconName } from './Icon.svelte'
  let { title, icon, lead = '', help = '', actions, tabs = [], controls, children }: { title: string; icon: IconName; /** How things are now. What the page is for goes in the help. */ lead?: string; help?: string; actions?: Snippet; controls?: Snippet; /** The parts of the page, each with its address. */ tabs?: { name: string; href: string; here: boolean }[]; children: Snippet } = $props()
</script>

<svelte:head><title>{title} · Cefiro GPU Manager</title></svelte:head>
<header class={{ tabbed: tabs.length }}>
  {#if !actions}<Fins beside={!!lead} />{/if}
  <span class="tile"><Icon name={icon} size={20} /></span>
  <div class="words">
    <div class="helped"><h1>{title}</h1>{#if help}<Help about={title} text={help} />{/if}</div>
    {#if lead}<p class="lead">{lead}</p>{/if}
  </div>
  {#if actions}<div class="row actions">{@render actions()}</div>{/if}
</header>
{#if tabs.length}
  <div class="toolbar">
    <nav class="tabs" aria-label={t(`Partes de ${title}`, `Parts of ${title}`)}>
      {#each tabs as x (x.href)}<a href={x.href} aria-current={x.here ? 'page' : undefined}>{x.name}</a>{/each}
    </nav>
    {@render controls?.()}
  </div>
{/if}
<div class="stack">{@render children()}</div>

<style>
  header {
    position: relative;
    isolation: isolate;
    display: grid;
    grid-template-columns: 36px minmax(0, 1fr) auto;
    align-items: center;
    gap: 4px 12px;
    padding: 22px 0 20px;
  }
  .tabbed {
    padding-bottom: 8px;
  }
  .toolbar {
    display: flex;
    justify-content: space-between;
    align-items: end;
    gap: 12px;
    margin-bottom: 16px;
    border-bottom: 1px solid var(--line);
  }
  .tabs {
    display: flex;
    gap: 4px 24px;
    overflow-x: auto;
    scrollbar-width: none;
  }
  .tabs a {
    flex: none;
    padding: 12px 2px;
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
    width: 36px;
    height: 36px;
    border-radius: 9px;
    background: var(--accent-soft);
    color: var(--accent);
  }
  .words {
    display: grid;
    gap: 4px;
  }
  h1 {
    padding: 2px 0;
  }
  .actions {
    justify-content: end;
  }
  .actions:not(:has(*)) {
    display: none;
  }
  @container page (max-width: 620px) {
    .toolbar {
      display: grid;
      grid-template-columns: minmax(0, 1fr);
      border: none;
    }
    .tabs {
      border-bottom: 1px solid var(--line);
    }
  }
  @container page (max-width: 760px) {
    header {
      padding: 16px 0;
      grid-template-columns: 36px minmax(0, 1fr);
      gap: 12px;
    }
    h1 {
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
