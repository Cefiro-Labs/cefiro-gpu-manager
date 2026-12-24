<script lang="ts">
  // One of the ways to go, as a card. What it costs is in sight; what it brings, for whoever
  // asks.
  import type { Snippet } from 'svelte'
  import { t } from '../lib/i18n.svelte'
  import Help from './Help.svelte'
  import Icon from './Icon.svelte'

  interface Props {
    group: string
    value: string
    title: string
    /** What it is for, in a few words. */
    lead: string
    on: boolean
    disabled?: boolean
    /** Drawn as one that cannot be had, though it may still be read. */
    off?: boolean
    /** More about it, for the help. */
    help?: string
    yes?: string[]
    no?: string[]
    onpick: () => void
    pills?: Snippet
    children?: Snippet
  }
  let { group, value, title, lead, on, disabled = false, off = false, help = '', yes = [], no = [], onpick, pills, children }: Props = $props()
  const id = $props.id()
</script>

<div class={['choice', 'panel', on && 'on', off && 'off']}>
  <div class="head">
    <label>
      <input type="radio" name={group} {value} checked={on} {disabled} onchange={onpick} aria-describedby={id} />
      <span class="name"><strong>{title}</strong>{#if pills}<span class="pills">{@render pills()}</span>{/if}</span>
    </label>
    {#if help || yes.length}
      <Help about={title} text={help}>
        {#if yes.length}<ul>{#each yes as y}<li class="yes"><Icon name="plus" /><span>{y}</span></li>{/each}</ul>{/if}
      </Help>
    {/if}
  </div>
  <div class="body" {id}>
    <span class="muted">{lead}</span>
    {#each no as n}<span class="no"><Icon name="minus" /><span><span class="visually-hidden">{t('En contra:', 'Con:')}{' '}</span>{n}</span></span>{/each}
    {@render children?.()}
  </div>
</div>

<style>
  .choice {
    position: relative;
    display: grid;
    gap: 8px;
    align-content: start;
    transition: border-color 150ms var(--ease);
  }
  .choice:hover {
    border-color: var(--line-strong);
  }
  .on,
  .on:hover {
    border-color: var(--accent);
    box-shadow: inset 0 0 0 1px var(--accent);
  }
  .off {
    background: var(--sunken);
  }
  .on strong {
    color: var(--accent);
  }
  .head {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    align-items: start;
    gap: 12px;
  }
  label {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    align-items: start;
    gap: 12px;
    cursor: pointer;
  }
  .off label {
    cursor: default;
  }
  /* The whole card chooses, except for what does something else. */
  label::after {
    content: '';
    position: absolute;
    inset: 0;
    border-radius: inherit;
  }
  .head > :global(.help),
  .body :global(:is(a, button)) {
    position: relative;
    z-index: 1;
  }
  /* Above what makes the whole card choose, so that it can be pressed itself. */
  label input {
    position: relative;
    z-index: 1;
    margin-top: 2px;
  }
  .name {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px 8px;
  }
  .name strong {
    margin-right: auto;
  }
  .pills {
    display: flex;
    flex-wrap: wrap;
    gap: 4px 8px;
  }
  .pills:empty {
    display: none;
  }
  /* What it is good for starts where its name does. */
  .body {
    display: grid;
    gap: 8px;
    margin-left: 28px;
  }
  .yes,
  .no {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 8px;
  }
  :is(.yes, .no) > :global(svg) {
    margin-top: 2px;
    color: var(--ink-3);
  }
  .no {
    color: var(--ink-2);
  }
</style>
