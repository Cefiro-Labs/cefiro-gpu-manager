<script lang="ts">
  import { app, resource } from '../lib/app.svelte'
  import { pageOf } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { Check } from '../lib/types'
  import { cardName } from '../lib/vf'
  import CardPanel from '../ui/CardPanel.svelte'
  import Icon from '../ui/Icon.svelte'
  import Mark from '../ui/Mark.svelte'
  import Notice from '../ui/Notice.svelte'
  import Page from '../ui/Page.svelte'

  const gpus = $derived(app.state?.gpus ?? [])
  const checks = resource<Check[]>(() => 'doctor')
  const issues = $derived((checks.value ?? []).filter((c) => c.status === 'fail' || c.status === 'warn'))
  /** Whether all is well, in one sentence. */
  const verdict = $derived.by(() => {
    if (!gpus.length) return t('No se ha encontrado ninguna tarjeta Battlemage en este equipo', 'No Battlemage card was found in this machine')
    const one = gpus.length === 1
    if (issues.some((c) => c.status === 'fail')) return t('Hay un problema que conviene resolver ya', 'There is a problem worth solving now')
    if (gpus.some((g) => app.samples[g.bdf]?.mode === 'silent'))
      return one ? t('La tarjeta no contesta, o se está escribiendo su firmware', 'The card does not answer, or its firmware is being written') : t('Una de las tarjetas no contesta, o se está escribiendo su firmware', 'One of the cards does not answer, or its firmware is being written')
    // What comes before does not wait for the diagnosis: on a card that hangs it never comes.
    if (!checks.value) return ''
    // The list just below already says it.
    if (issues.length) return ''
    return one ? t('La tarjeta funciona y no hay nada pendiente', 'The card works and nothing is pending') : t('Las tarjetas funcionan y no hay nada pendiente', 'The cards work and nothing is pending')
  })
  const card = (c: Check) => {
    const g = gpus.find((x) => x.bdf === c.gpu)
    return g && gpus.length > 1 ? cardName(g, gpus) : ''
  }
</script>

<Page icon="overview" title={t('Resumen', 'Overview')} lead={verdict}>
  {#if issues.length}
    <section class="panel stack">
      <h2>{t('Conviene revisar', 'Worth a look')}</h2>
      <ul class="rows">
        {#each issues.slice(0, 5) as c}
          <li><Mark level={c.status === 'fail' ? 'fail' : 'warn'} label={c.status === 'fail' ? t('Hay que arreglarlo', 'Needs fixing') : t('Conviene revisar', 'Worth a look')} /><a href="#/{pageOf(c.page || 'doctor')}" onclick={() => c.gpu && app.choose(c.gpu)}><span class="what"><span>{tx(c.title)}</span>{#if card(c)}<span class="muted">{card(c)}</span>{/if}</span> <Icon name="chevron" size={14} /></a></li>
        {/each}
      </ul>
      <p class="all"><a href="#/doctor">{issues.length > 5 ? t(`Ver los ${issues.length} avisos, explicados`, `See all ${issues.length} findings, explained`) : t('Qué significan y cómo se arreglan', 'What they mean and how to fix them')}</a></p>
    </section>
  {/if}

  {#if !gpus.length}
    <Notice title={t('Qué comprobar', 'What to check')}>
      <p>{t('Mira si aparece en el host con «lspci -nn | grep 8086:e2». Si no sale, revisa que esté bien encajada y que el puerto PCIe esté activo en la BIOS.', 'See whether the host lists it with “lspci -nn | grep 8086:e2”. If not, check that it is well seated and that the PCIe slot is enabled in the BIOS.')}</p>
    </Notice>
  {/if}

  {#each gpus as g (g.bdf)}<CardPanel {g} />{/each}
</Page>

<style>
  li {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 12px;
  }
  li a {
    display: flex;
    justify-content: space-between;
    align-items: start;
    gap: 12px;
    color: var(--ink);
    text-decoration: none;
  }
  .what {
    flex: 1;
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    gap: 0 24px;
  }
  li a:hover {
    color: var(--accent);
  }
  li :global(a svg) {
    margin: 3px 0;
    color: var(--ink-3);
  }
  @media (pointer: coarse) {
    li a {
      margin-block: -12px;
      padding-block: 12px;
    }
  }
  .all {
    padding-top: 16px;
  }
  .rows + .all {
    margin-inline: calc(-1 * var(--pad));
    padding-inline: var(--pad);
    border-top: 1px solid var(--line);
  }
  :global(.panel) > .rows:not(:last-child) {
    margin-bottom: -16px;
  }
</style>
