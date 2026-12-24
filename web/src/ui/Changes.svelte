<script lang="ts">
  // What an image changes. What is lost is explained in sight; what is won or
  // just changes, for whoever asks.
  import { t, tx } from '../lib/i18n.svelte'
  import type { Change } from '../lib/types'
  import Help from './Help.svelte'
  import Icon from './Icon.svelte'

  let { changes, known = '' }: { changes: Change[]; /** The one that the heading above already explains. */ known?: string } = $props()
  const looks = {
    gain: { icon: 'plus', name: () => t('Ganas', 'You gain') },
    loss: { icon: 'minus', name: () => t('Pierdes', 'You lose') },
    keep: { icon: 'keep', name: () => t('Se mantiene', 'Kept') },
    neutral: { icon: 'chevron', name: () => t('Cambia', 'Changes') },
  } as const
  const sentence = (s: string) => s.charAt(0).toUpperCase() + s.slice(1)
</script>

<ul>
  {#each changes as c}
    <li class={c.effect}>
      <span class="mark"><Icon name={looks[c.effect].icon} /></span>
      <div>
        <div class="head">
          <div class="helped"><strong>{tx(c.label)}</strong>{#if tx(c.note) && (c.effect === 'gain' || c.effect === 'neutral') && tx(c.label) !== known}<Help about={tx(c.label)} text={sentence(tx(c.note))} />{/if}</div>
          <span class="effect">{looks[c.effect].name()}</span>
        </div>
        {#if tx(c.before) || tx(c.after)}
          <p class="num">
            {#if tx(c.before) && tx(c.before) !== tx(c.after)}<span class="before">{tx(c.before)}</span> <span aria-label={t('pasa a', 'becomes')}>→</span>{' '}
            {/if}{tx(c.after) || t('nada', 'nothing')}
          </p>
        {/if}
        {#if tx(c.note) && c.effect === 'loss'}<p class="muted small">{sentence(tx(c.note))}</p>{/if}
      </div>
    </li>
  {/each}
</ul>

<style>
  li {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 12px;
    padding: 12px 0;
    border-bottom: 1px solid var(--line);
  }
  li:last-child {
    padding-bottom: 0;
    border: 0;
  }
  .head {
    display: flex;
    justify-content: space-between;
    gap: 8px;
  }
  .effect {
    font-size: 13px;
    color: var(--ink-3);
    white-space: nowrap;
  }
  .before {
    color: var(--ink-3);
  }
  .mark {
    display: grid;
    place-items: center;
    height: 20px;
    color: var(--ink-3);
  }
  .gain .mark,
  .gain .effect {
    color: var(--good-ink);
  }
  .loss .mark {
    height: 16px;
    margin: 2px 0;
    border-radius: 4px;
    background: var(--critical-soft);
  }
  .loss .mark,
  .loss .effect {
    color: var(--critical-ink);
  }
</style>
