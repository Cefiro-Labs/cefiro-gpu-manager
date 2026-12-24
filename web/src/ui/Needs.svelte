<script lang="ts">
  import { t, tx } from '../lib/i18n.svelte'
  import type { Need } from '../lib/types'
  import Help from './Help.svelte'
  import Mark from './Mark.svelte'

  /** What a control takes on this machine, and how to get what is missing. */
  let { needs }: { needs: Need[] } = $props()
  /** What to do about it, or a warning, is in sight. The rest is for whoever asks. */
  const plain = (n: Need) => n.status === 'missing' || n.status === 'warn'
  const marks = { ok: 'ok', missing: 'warn', unknown: 'info', warn: 'warn' } as const
  const says = $derived({ ok: t('Lo tienes', 'You have it'), missing: t('Falta', 'Missing'), unknown: t('No se sabe', 'Not known'), warn: t('Ojo', 'Careful') })
  const places: Record<string, () => string> = {
    firmware: () => t('Ir a Firmware', 'Go to Firmware'),
    boot: () => t('Ir a Arranque', 'Go to Boot'),
    doctor: () => t('Ir a Diagnóstico', 'Go to Diagnostics'),
  }
</script>

<ul>
  {#each needs as n (n.id)}
    <li class={n.status}>
      <Mark level={marks[n.status]} />
      <div>
        <div class="helped"><p><strong>{tx(n.title)}</strong> <span class="says small">{says[n.status]}</span></p>{#if plain(n) ? tx(n.more) : tx(n.detail)}<Help about={tx(n.title)} text={plain(n) ? tx(n.more) : tx(n.detail)} />{/if}</div>
        {#if plain(n) && tx(n.detail)}<p class="small muted">{tx(n.detail)}</p>{/if}
        {#if n.commands?.length}
          <p class="small">{t('En una terminal del host, como root:', 'In a terminal of the host, as root:')}</p>
          <pre>{n.commands.join('\n')}</pre>
        {/if}
        {#if n.page && places[n.page]}<p class="small"><a href="#/{n.page}">{places[n.page]?.()}</a></p>{/if}
        {#if n.link}<p class="small"><a href={n.link} target="_blank" rel="noreferrer">{t('Ver el proyecto', 'See the project')}</a></p>{/if}
      </div>
    </li>
  {/each}
</ul>

<style>
  ul {
    display: grid;
    gap: 16px;
  }
  li {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 12px;
  }
  li > div {
    display: grid;
    gap: 4px;
    max-width: 72ch;
  }
  .says {
    color: var(--ink-3);
  }
  .missing .says,
  .warn .says {
    color: var(--warning-ink);
  }
</style>
