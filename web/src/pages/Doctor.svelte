<script lang="ts">
  import { app, resource } from '../lib/app.svelte'
  import { pageName, pageOf } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { Check } from '../lib/types'
  import { cardModel } from '../lib/vf'
  import Help from '../ui/Help.svelte'
  import Icon from '../ui/Icon.svelte'
  import Mark from '../ui/Mark.svelte'
  import Notice from '../ui/Notice.svelte'
  import Page from '../ui/Page.svelte'

  const checks = resource<Check[]>(() => 'doctor')
  const groups = $derived(
    [
      { status: 'fail', title: t('Hay que arreglarlo', 'Needs fixing'), icon: 'fail' },
      { status: 'warn', title: t('Conviene revisar', 'Worth a look'), icon: 'warn' },
      { status: 'info', title: t('Bueno saberlo', 'Good to know'), icon: 'info' },
      { status: 'ok', title: t('Comprobado', 'Checked'), icon: 'ok' },
    ].map((g) => ({ ...g, list: merge((checks.value ?? []).filter((c) => c.status === g.status)) })) as Group[],
  )
  type Row = Check & { cards: string[] }
  interface Group {
    status: Check['status']
    title: string
    icon: 'fail' | 'warn' | 'info' | 'ok'
    list: Row[]
  }
  const calm = $derived(!groups.some((g) => g.list.length && g.status !== 'ok'))
  /** Several cards with the same result share a line. */
  function merge(list: Check[]): Row[] {
    const out: Row[] = []
    for (const c of list) {
      const name = card(c.gpu)
      const twin = out.find((r) => r.id === c.id && c.gpu && [r.title, r.detail, r.fix].every((x, i) => tx(x) === tx([c.title, c.detail, c.fix][i])) && !r.evidence && !c.evidence)
      if (twin) twin.cards.push(name)
      else out.push({ ...c, cards: name ? [name] : [] })
    }
    return out
  }
  const card = (bdf?: string) => {
    const g = app.state?.gpus.find((x) => x.bdf === bdf)
    return g && (app.state?.gpus.length ?? 0) > 1 ? `${cardModel(g, app.state?.gpus)} ${g.bdf.slice(5)}` : ''
  }
  /** What the most usual ones cost, in a few words. Of the rest, all that is known is in sight. */
  function brief(c: Check): { said: string; more?: string } {
    if (c.id === 'guests.card' && c.status === 'fail') return { said: t('Al arrancar esa VM, el host pierde la tarjeta y desaparecen todas las particiones.', 'When that VM starts, the host loses the card and every partition disappears.'), more: t('Las VM que las estén usando se quedan sin gráfica.', 'The VMs using them are left without a GPU.') }
    if (c.id === 'guests.card') return { said: t('A varias personas se les colgó el equipo entero en ese momento.', 'Several people had the whole machine hang at that moment.'), more: t('El hipervisor le quita la tarjeta al host sobre la marcha, y la tarjeta tiene ATS activo.', 'The hypervisor takes the card from the host on the fly, and the card has ATS on.') }
    if (c.id === 'boot.pending') return { said: t('Las VM que tienen una partición no arrancarán.', 'The VMs that have a partition will not start.') }
    return { said: '' }
  }
  function visit(c: Check) {
    if (c.gpu) app.choose(c.gpu)
  }
</script>

{#snippet link(c: Check)}{#if c.page}{const to = $derived(pageOf(c.page))}<a href="#/{to}" onclick={() => visit(c)}>{t(`Ir a ${pageName(to)}`, `Go to ${pageName(to)}`)}</a>{/if}{/snippet}

{#snippet rows(g: Group)}
  <ul class="rows">
    {#each g.list as c (c.id + c.gpu)}
      {#snippet cards()}{#if c.cards.length}<span class="cards small num">{c.cards.join(', ')}</span>{/if}{/snippet}
      {#snippet line()}<Mark level={g.icon} /><span>{tx(c.title)}</span>{@render cards()}{/snippet}
      <li>
        {#if g.status === 'fail' || g.status === 'warn'}
          {const x = $derived(brief(c))}
          {const said = $derived(x.said || tx(c.detail))}
          <div class="line">
            <Mark level={g.icon} />
            <div class="helped"><strong>{tx(c.title)}</strong>{#if x.more}<Help about={tx(c.title)} text={x.more} />{/if}</div>
            {@render cards()}
          </div>
          <div class="stack tight inner">
            {#if said}<p>{said}</p>{/if}
            {#if tx(c.fix)}<p><strong>{t('Qué hacer:', 'What to do:')}</strong> {tx(c.fix)}</p>{/if}
            {#if c.page}<p>{@render link(c)}</p>{/if}
            <!-- What to do often speaks of the lines below. -->
            {#if c.evidence}<details class="small" open={!x.said}><summary class="data">{t('Datos técnicos', 'Technical data')}</summary><pre>{c.evidence}</pre></details>{/if}
          </div>
        {:else if tx(c.detail) || tx(c.fix) || c.page || c.evidence}
          <details>
            <summary>{@render line()}</summary>
            <div class="stack tight inner">
              {#if tx(c.detail)}<p>{tx(c.detail)}</p>{/if}
              {#if tx(c.fix)}<p><strong>{t('Qué hacer:', 'What to do:')}</strong> {tx(c.fix)}</p>{/if}
              {#if c.page}<p>{@render link(c)}</p>{/if}
              {#if c.evidence}<pre>{c.evidence}</pre>{/if}
            </div>
          </details>
        {:else}<div class="line">{@render line()}</div>{/if}
      </li>
    {/each}
  </ul>
{/snippet}

<Page icon="doctor" title={t('Diagnóstico', 'Diagnostics')} help={t('Busca los problemas conocidos de estas tarjetas en Linux y te dice cómo resolverlos.', 'It looks for the known problems of these cards on Linux and tells you how to solve them.')}>
  {#snippet actions()}
    <button class="btn small" disabled={checks.loading} onclick={() => checks.reload()}><Icon name="refresh" /> {checks.loading ? t('Comprobando…', 'Checking…') : t('Comprobar otra vez', 'Check again')}</button>
    <a class="btn small" href="/api/bundle" download><Icon name="down" /> {t('Informe para pedir ayuda', 'Report to ask for help')}</a>
  {/snippet}
  <div class="helped report">
    <p class="small muted">{t('Revisa el informe antes de publicarlo', 'Look through the report before posting it')}</p>
    <Help about={t('Informe para pedir ayuda', 'Report to ask for help')} text={t('Es un .zip sin nombre del equipo, direcciones, números de serie ni nombres de tus máquinas.', 'It is a .zip without host name, addresses, serial numbers or the names of your machines.')} />
  </div>
  {#if checks.error}<Notice level="danger" title={checks.error} />{/if}
  {#each groups as g (g.status)}
    {#if g.list.length && g.status !== 'ok'}
      <section class="panel {g.status}">
        <h2>{g.title} <span class="muted num">{g.list.length}</span></h2>
        {@render rows(g)}
      </section>
    {:else if g.list.length}
      <section class="panel ok">
        <details class="passed">
          <summary>
            <Mark level="ok" />
            <span><strong>{calm ? t('Todo lo que se ha comprobado está bien', 'Everything that was checked is fine') : t('Lo demás está bien', 'The rest is fine')}</strong> <span class="muted">{g.list.length === 1 ? t('1 comprobación', '1 check') : t(`${g.list.length} comprobaciones`, `${g.list.length} checks`)}</span></span>
          </summary>
          {@render rows(g)}
        </details>
      </section>
    {/if}
  {/each}
</Page>

<style>
  /* Under its button. */
  .report {
    justify-content: end;
  }
  h2 {
    margin-bottom: 16px;
  }
  .rows > li {
    padding-block: 0;
  }
  /* The result first, whose it is at the end, and the arrow to open it. */
  summary:not(.data),
  .line {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr) auto 16px;
    gap: 12px;
    align-items: start;
    padding: 12px 0;
  }
  summary:not(.data)::before {
    grid-area: 1 / 4;
    margin: 2px 0;
  }
  .cards {
    color: var(--ink-3);
  }
  .ok :is(summary, .line) {
    padding: 6px 0;
    color: var(--ink-2);
  }
  @media (pointer: coarse) {
    .ok :is(summary, .line) {
      padding: 12px 0;
    }
  }
  /* All that is well fits in a line. */
  .ok .passed > summary {
    margin: calc(-1 * var(--pad));
    padding: 16px var(--pad);
    color: var(--ink);
  }
  .ok .passed[open] > summary {
    margin-bottom: 0;
  }
  .inner {
    max-width: 88ch;
    padding: 0 0 20px 28px;
  }
  .inner p {
    color: var(--ink-2);
  }
  .inner strong {
    color: var(--ink);
  }
  pre {
    margin-top: 8px;
    max-height: 240px;
  }
  @container page (max-width: 760px) {
    .report {
      justify-content: start;
    }
  }
  @media (max-width: 640px) {
    summary:not(.data),
    .line {
      grid-template-columns: 16px minmax(0, 1fr) 16px;
      gap: 0 12px;
    }
    summary:not(.data)::before {
      grid-area: 1 / 3;
    }
    .cards {
      grid-area: 2 / 2;
    }
  }
</style>
