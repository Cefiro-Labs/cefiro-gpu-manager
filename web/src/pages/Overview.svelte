<script lang="ts">
  import { app, resource } from '../lib/app.svelte'
  import { pageName, pageOf } from '../lib/format'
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
  // The first five always include failures before warnings, regardless of the order of the cards.
  const issues = $derived((checks.value ?? []).filter((c) => c.status === 'fail' || c.status === 'warn').sort((a, b) => Number(b.status === 'fail') - Number(a.status === 'fail')))
  /** Whether all is well, in one sentence. */
  const verdict = $derived.by(() => {
    if (!gpus.length) return t('No se ha encontrado ninguna tarjeta Battlemage en este equipo', 'No Battlemage card was found in this machine')
    const one = gpus.length === 1
    if (issues.some((c) => c.status === 'fail')) return t('Hay un problema que conviene resolver ya', 'There is a problem worth solving now')
    if (gpus.some((g) => app.samples[g.bdf]?.mode === 'silent'))
      return one ? t('La tarjeta no contesta, o se está escribiendo su firmware', 'The card does not answer, or its firmware is being written') : t('Una de las tarjetas no contesta, o se está escribiendo su firmware', 'One of the cards does not answer, or its firmware is being written')
    // What comes before does not wait for the diagnosis: on a card that hangs it never comes.
    if (!checks.value || checks.error || !app.online) return ''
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
  {#if checks.error}
    <Notice level="warn" title={t('No se pudo completar el diagnóstico', 'Diagnostics could not be completed')}>
      <p>{checks.error} <a href="#/doctor">{t('Ver diagnóstico', 'See diagnostics')}</a></p>
    </Notice>
  {/if}
  {#if issues.length}
    <section class="panel findings">
      <div class="row between">
        <div class="row">
          <h2>{t('Conviene revisar', 'Worth a look')}</h2>
          <span class={['count num', { failed: issues[0]?.status === 'fail' }]}>{issues.length}</span>
        </div>
        <a class="all" href="#/doctor">{issues.length > 5 ? t(`Ver los ${issues.length} avisos`, `See all ${issues.length} findings`) : t('Ver diagnóstico', 'See diagnostics')}<Icon name="arrow" size={15} /></a>
      </div>
      <ul class="rows">
        {#each issues.slice(0, 5) as c}
          {const to = $derived(pageOf(c.page || 'doctor'))}
          <li>
            <a href="#/{to}" onclick={() => c.gpu && app.choose(c.gpu)}>
              <Mark level={c.status === 'fail' ? 'fail' : 'warn'} label={c.status === 'fail' ? t('Hay que arreglarlo', 'Needs fixing') : t('Conviene revisar', 'Worth a look')} />
              <span class="what"><span>{tx(c.title)}</span>{#if card(c)}<span class="muted">{card(c)}</span>{/if}</span>
              <span class="to">{pageName(to)} <Icon name="chevron" size={14} /></span>
            </a>
          </li>
        {/each}
      </ul>
    </section>
  {/if}

  {#if !gpus.length}
    <Notice title={t('Qué comprobar', 'What to check')}>
      <p>{t('Mira si aparece en el host con «lspci -nn | grep 8086:e2». Si no sale, revisa que esté bien encajada y que el puerto PCIe esté activo en la BIOS.', 'See whether the host lists it with “lspci -nn | grep 8086:e2”. If not, check that it is well seated and that the PCIe slot is enabled in the BIOS.')}</p>
    </Notice>
  {/if}

  <div class="devices">
    {#each gpus as g (g.bdf)}<CardPanel {g} />{/each}
  </div>
</Page>

<style>
  .findings {
    padding-top: 0;
  }
  .findings > .row {
    padding-block: 12px;
  }
  .count {
    padding: 0 7px;
    background: var(--warning-soft);
    color: var(--warning-ink);
    border-radius: 6px;
    font-weight: 600;
    font-size: 13px;
  }
  .failed {
    color: var(--critical-ink);
    background: var(--critical-soft);
  }
  .all,
  .to {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-size: 13px;
    font-weight: 530;
    color: var(--accent);
    text-decoration: none;
  }
  .all:hover {
    text-decoration: underline;
  }
  .rows > li {
    padding: 0;
  }
  li a {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr) auto;
    align-items: start;
    gap: 12px;
    padding: 11px var(--pad);
    color: var(--ink);
    text-decoration: none;
  }
  li:last-child a {
    border-radius: 0 0 11px 11px;
  }
  li a:hover {
    background: var(--sunken);
  }
  .what {
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    gap: 2px 20px;
  }
  .what .muted {
    font-size: 13px;
  }
  .to {
    justify-content: end;
    min-width: 116px;
  }
  .devices {
    display: grid;
    gap: 20px;
    grid-template-columns: minmax(0, 1fr);
  }
  @container page (min-width: 1560px) {
    .devices:has(> :global(:nth-child(2))) {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
    .devices > :global(:last-child:nth-child(odd)) {
      grid-column: 1 / -1;
    }
  }
  @container page (max-width: 680px) {
    .findings > .row {
      gap: 4px 8px;
      padding-block: 10px;
    }
    li a {
      gap: 4px 8px;
    }
    .what {
      display: contents;
    }
    .what > :first-child {
      grid-column: 2 / -1;
    }
    .what .muted {
      grid-column: 2;
    }
    .to {
      grid-column: 3;
      min-width: 0;
    }
  }
</style>
