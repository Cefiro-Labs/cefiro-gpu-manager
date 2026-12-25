<script lang="ts">
  import { app } from '../lib/app.svelte'
  import { num, pageName, pageOf } from '../lib/format'
  import { lang, t, tx } from '../lib/i18n.svelte'
  import { follow } from '../lib/logs.svelte'
  import type { LogBoot, LogLine, LogMeaning } from '../lib/types'
  import { userName, vfColor, vfTitle } from '../lib/vf'
  import Help from './Help.svelte'
  import Icon from './Icon.svelte'
  import Notice from './Notice.svelte'

  const card = $derived(app.gpu?.bdf)
  let pickedBoot = $state<{ card: string | undefined; n: number }>({ card: undefined, n: 0 })
  const boot = $derived(pickedBoot.card === card ? pickedBoot.n : 0)
  let source = $state('')
  let about = $state('')
  let level = $state<'' | 'info' | 'warn'>('')
  let search = $state('')
  let explain = $state(localStorage.getItem('explain') !== 'no')
  $effect(() => localStorage.setItem('explain', explain ? 'yes' : 'no'))

  const logs = follow(
    () => card,
    () => boot,
    () => 3000,
  )
  const l = $derived(logs.value)
  $effect(() => {
    void card
    about = ''
    source = ''
    atEnd = true
  })
  $effect(() => {
    if (source && l && !l.lines.some((x) => x.source === source)) source = ''
  })

  const names: Record<LogLine['source'], () => string> = {
    kernel: () => 'Kernel',
    guests: () => t('Máquinas', 'Machines'),
    fwupd: () => 'fwupd',
    cefiro: () => 'Cefiro',
  }
  const levels: Record<LogLine['level'], () => string> = {
    serious: () => t('Grave', 'Serious'),
    warn: () => t('Aviso', 'Warning'),
    info: () => t('Para saber', 'Worth knowing'),
    ok: () => t('Normal', 'Normal'),
  }
  const rank = { ok: 0, info: 1, warn: 2, serious: 3 }

  const locale = $derived(lang.value === 'es' ? 'es-ES' : 'en-GB')
  const clock = $derived(new Intl.DateTimeFormat(locale, { hour: '2-digit', minute: '2-digit', second: '2-digit' }))
  const dayOf = $derived(new Intl.DateTimeFormat(locale, { weekday: 'long', day: 'numeric', month: 'long' }))
  const short = $derived(new Intl.DateTimeFormat(locale, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' }))
  /** When the last of several equal ones was, with its day if it is another. */
  const until = (x: LogLine) => {
    if (!x.last) return undefined
    const [day, at] = [short.format(x.last), clock.format(x.last)]
    return dayOf.format(x.last) === dayOf.format(x.t) ? t(`Hasta las ${at}`, `Until ${at}`) : t(`Hasta el ${day}`, `Until ${day}`)
  }
  const bootName = (b: LogBoot) =>
    b.n === 0 ? t('Arranque actual', 'Current start') : b.first ? t(`Anterior (${short.format(b.first)})`, `Earlier (${short.format(b.first)})`) : t(`Arranque ${b.n}`, `Start ${b.n}`)

  function part(n: number) {
    const v = app.gpu?.vfs.find((x) => x.n === n)
    return v ? v.label || (v.users[0] ? userName(v.users[0]) : vfTitle(v)) : t(`Partición ${n}`, `Partition ${n}`)
  }
  const parts = $derived([...new Set((l?.lines ?? []).map((x) => x.vf ?? 0))].filter(Boolean).sort((a, b) => a - b))
  const words = (x: LogLine) => (x.own ? tx(x.own) : x.text)
  /** What is seen beside a line when nobody has explained it. */
  const stranger = $derived(t('Cefiro no conoce este mensaje', 'Cefiro does not know this message'))
  const beside = (x: LogLine) => (x.means ? tx(l?.means[x.means]?.text) : x.own || x.level === 'ok' ? '' : stranger)

  const rest = $derived((l?.lines ?? []).filter((x) => (!source || x.source === source) && (!about || String(x.vf ?? 0) === about)))
  const wanted = $derived(search.trim().toLowerCase())
  const found = $derived(wanted ? rest.filter((x) => `${words(x)} ${beside(x)}`.toLowerCase().includes(wanted)) : rest)
  const rows = $derived(level ? found.filter((x) => rank[x.level] >= rank[level as 'info' | 'warn']) : found)
  const filtered = $derived(!!(source || about || level || wanted))
  function clear() {
    source = about = level = search = ''
  }
  function showStrangers() {
    clear()
    search = stranger
  }

  /** Each line, with the day when it changes and without saying twice in a row what it means. */
  const shown = $derived.by(() => {
    let day = ''
    let said = ''
    return rows.map((x) => {
      const d = x.t ? dayOf.format(x.t) : ''
      const m = x.means ? l?.means[x.means] : undefined
      const again = !!x.means && x.means === said
      said = x.means ?? ''
      const first = d !== day
      day = d
      return { x, m, again, day: first ? d : '' }
    })
  })

  const stand = $derived(
    (l?.found ?? []).flatMap((f) => {
      const m = l?.means[f.means]
      return m ? [{ ...m, ...f }] : []
    }),
  )
  let everything = $state(false)
  const unread = $derived(l?.sources.find((s) => s.id === 'kernel' && s.reason.es)?.reason)
  /** Whatever keeps from saying that there is nothing to look at. */
  const doubts = $derived.by(() => {
    const out: { id: string; title: string; text?: string; help?: string }[] = []
    if (!l) return out
    if (unread) out.push({ id: 'unread', title: t('Sin lo que dice el kernel no se sabe si hay algo que mirar', 'Without what the kernel says there is no telling whether anything needs a look'), text: tx(unread) })
    if (l.more) out.push({ id: 'more', title: t('Todavía falta por leer', 'There is still more to read'), text: t('Faltan las últimas líneas', 'The last lines are missing'), help: t('El registro es muy largo o el disco va lento. Se sigue leyendo solo.', 'The log is very long or the disk is slow. It goes on being read by itself.') })
    if (l.unknown) out.push({ id: 'unknown', title: l.unknown === 1 ? t('Hay 1 mensaje que Cefiro no conoce', 'There is 1 message that Cefiro does not know') : t(`Hay ${l.unknown} mensajes que Cefiro no conoce`, `There are ${l.unknown} messages that Cefiro does not know`), help: t('Quien los escribió los marcó como aviso o como error. Pueden no tener importancia, pero Cefiro no puede decirlo.', 'Whoever wrote them marked them as a warning or as an error. They may not matter, but Cefiro cannot tell.') })
    if (l.failed) out.push({ id: 'failed', title: l.failed === 1 ? t('Un cambio de Cefiro no salió bien', 'One change by Cefiro went wrong') : t(`${l.failed} cambios de Cefiro no salieron bien`, `${l.failed} changes by Cefiro went wrong`), help: t('En la lista está cuándo fue.', 'The list says when it was.') })
    if (!l.whole && !unread && !l.more && !stand.length) out.push({ id: 'start', title: t('Faltan líneas de este arranque', 'Some lines of this start are missing'), text: t('No se sabe si decían algo importante', 'There is no telling whether they said anything that matters'), help: t('Ya no se guardan o no se han podido leer. En las demás no hay nada preocupante que Cefiro conozca.', 'They are no longer kept, or could not be read. In the others there is nothing worrying that Cefiro knows.') })
    return out
  })
  const silent = $derived(t('La tarjeta no escribe nada cuando frena por calor o por consumo. Eso se ve en Medidas.', 'The card writes nothing when heat or power slows it down. That is seen in Readings.'))
  /** Only what the kernel says, when nobody keeps what the others say. */
  const kernelOnly = $derived(!!l?.sources.some((s) => s.reason.es))
  const doubtful = $derived(t('La línea no dice de qué dispositivo o VM habla, y puede no ser esta tarjeta.', 'The line does not say which device or VM it is about, and it may not be this card.'))
  /** The same sentence after a colon. */
  const goingOn = (s: string) => s.replace(/^\p{Lu}(?=\p{Ll})/u, (c) => c.toLowerCase())
  const times = (n: number) => (l?.whole && !l.more ? (n === 1 ? t('Una vez', 'Once') : t(`${num(n)} veces`, `${num(n)} times`)) : n === 1 ? t('Al menos una vez', 'At least once') : t(`Al menos ${num(n)} veces`, `At least ${num(n)} times`))
  /** The kernel also says how many it did not write, when there are too many in a row. */
  const unwritten = (n: number) => (n === 1 ? t('El kernel dejó sin escribir otra parecida.', 'The kernel left out another one like it.') : t(`El kernel dejó sin escribir otras ${num(n)} parecidas.`, `The kernel left out ${num(n)} more like them.`))

  let pane = $state<HTMLElement>()
  /** At the end, it follows what arrives. Further up, it stays where the person is reading. */
  let atEnd = $state(true)
  const onscroll = () => {
    if (pane) atEnd = pane.scrollHeight - pane.scrollTop - pane.clientHeight < 12
  }
  const toEnd = () => pane?.scrollTo({ top: pane.scrollHeight })
  $effect(() => {
    void shown
    void explain
    if (atEnd) toEnd()
  })
  $effect(() => {
    void boot
    atEnd = true
  })
</script>

{#snippet advice(m: LogMeaning, unsure?: boolean)}{#if unsure}{doubtful}{/if}{#if m.do.es}{#if unsure}{' '}{t('Si lo es:', 'If it is:')} {goingOn(tx(m.do))}{:else}{tx(m.do)}{/if}{/if}{/snippet}

{#if logs.error}<Notice level="danger" title={logs.error} />{/if}
{#if l}
  <section class={['panel stack found', !(stand.length || doubts.length) && 'calm']}>
    {#if stand.length || doubts.length}
      <h2>{t('Lo que conviene mirar', 'What is worth a look')}</h2>
      <ul class="rows">
        {#each everything ? stand : stand.slice(0, 5) as f (f.means + (f.unsure ?? ''))}
          <li class={f.level}>
            <Icon name={f.level === 'serious' ? 'fail' : 'warn'} />
            <div>
              <p><strong>{tx(f.text)}</strong></p>
              {#if f.unsure || f.do.es}<p>{@render advice(f, f.unsure)}{#if f.page}{' '}<a href="#/{pageOf(f.page)}">{t(`Ir a ${pageName(pageOf(f.page))}`, `Go to ${pageName(pageOf(f.page))}`)}</a>{/if}</p>{/if}
              <p class="small muted num">
                {times(f.count)}, {f.count === 1 ? t(`el ${short.format(f.last)}`, `on ${short.format(f.last)}`) : t(`la última el ${short.format(f.last)}`, `last on ${short.format(f.last)}`)}{#if f.vfs.length}, {t('en', 'in')} {f.vfs.map(part).join(', ')}{/if}{#if f.unwritten}. {unwritten(f.unwritten)}{/if}
              </p>
            </div>
          </li>
        {/each}
        {#if stand.length > 5}
          <li class="rest"><button class="link" onclick={() => (everything = !everything)}>{everything ? t('Ver menos', 'Show fewer') : t(`Ver las otras ${stand.length - 5}`, `Show the other ${stand.length - 5}`)}</button></li>
        {/if}
        {#each doubts as d (d.id)}
          <li class="doubt">
            <Icon name="info" />
            <div>
              <div class="helped"><strong>{d.title}</strong>{#if d.help}<Help about={d.title} text={d.help} />{/if}</div>
              <p>{d.text}{#if d.id === 'unknown'}<button class="link" onclick={showStrangers}>{t('Verlos', 'See them')}</button>{:else if d.id === 'failed'}<a href="#/settings">{t(`Ir a ${pageName('settings')}`, `Go to ${pageName('settings')}`)}</a>{/if}</p>
            </div>
          </li>
        {/each}
      </ul>
    {:else if l.lines.length}
      <div class="helped"><p class="fine"><Icon name="ok" /> <strong>{kernelOnly ? t('Nada preocupante en lo que ha escrito el kernel', 'Nothing worrying in what the kernel has written') : t('Nada preocupante en lo que ha escrito el sistema', 'Nothing worrying in what the system has written')}</strong></p><Help about={t('Nada preocupante', 'Nothing worrying')} text={silent} /></div>
    {:else}<p class="small muted">{silent}</p>{/if}
  </section>

  <div class="filters">
    {#if l.boots.length > 1}
      <label><span class="visually-hidden">{t('Arranque', 'Start')}</span>
        <select class="field" value={boot} onchange={(e) => (pickedBoot = { card, n: Number(e.currentTarget.value) })}>{#each l.boots as b (b.n)}<option value={b.n}>{bootName(b)}</option>{/each}</select>
      </label>
    {:else if l.unlisted}
      <p class="small muted">{t('Todavía no se ha podido leer qué arranques anteriores hay. Se vuelve a intentar solo.', 'Which earlier starts there are could not be read yet. It is tried again by itself.')}</p>
    {/if}
    <label><span class="visually-hidden">{t('Quién lo escribe', 'Who writes it')}</span>
      <select class="field" bind:value={source}>
        <option value="">{t('Todas las fuentes', 'All sources')}</option>
        {#each l.sources as s (s.id)}<option value={s.id} disabled={!l.lines.some((x) => x.source === s.id)}>{names[s.id]()}</option>{/each}
      </select>
    </label>
    {#if parts.length}
      <label><span class="visually-hidden">{t('De qué parte', 'About which part')}</span>
        <select class="field" bind:value={about}>
          <option value="">{t('Toda la tarjeta', 'The whole card')}</option>
          {#each parts as n (n)}<option value={String(n)}>{part(n)}</option>{/each}
        </select>
      </label>
    {/if}
    <input class="field search" type="search" bind:value={search} placeholder={t('Buscar', 'Search')} aria-label={t('Buscar en las líneas', 'Search the lines')} />
    <div class="segmented" role="group" aria-label={t('Qué se muestra', 'What is shown')}>
      <button aria-pressed={level === ''} onclick={() => (level = '')}>{t('Todo', 'All')} <span class="num">{found.length}</span></button>
      <button aria-pressed={level === 'info'} onclick={() => (level = 'info')}>{t('Menos lo normal', 'Except normal')} <span class="num">{found.filter((x) => x.level !== 'ok').length}</span></button>
      <button aria-pressed={level === 'warn'} onclick={() => (level = 'warn')}>{t('Avisos', 'Warnings')} <span class="num">{found.filter((x) => rank[x.level] >= 2).length}</span></button>
    </div>
  </div>

  <section class="panel log" aria-label={t('Líneas', 'Lines')}>
    <div class="head">
      <label class="check"><input type="checkbox" bind:checked={explain} /> {t('Explicar líneas', 'Explain lines')}</label>
      <span class="row">
        {#if boot === 0}
          {#if !atEnd}<button class="btn small" onclick={toEnd}><Icon name="down" /> {t('Ir a lo último', 'Go to the latest')}</button>{:else if !unread}<span class="small muted live">{t('En directo', 'Live')}</span>{/if}
        {/if}
        <a class="btn small" href="/api/gpus/{card}/logs/file?boot={boot}" download title={t('Sin nombres, números de serie ni direcciones de red', 'Without names, serial numbers or network addresses')}><Icon name="down" /> {t('Descargar', 'Download')}</a>
      </span>
    </div>
    <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
    <div class={['pane', { explain }]} bind:this={pane} {onscroll} tabindex="0" role="log" aria-live="off" aria-label={t('Lo que ha escrito el sistema sobre la tarjeta', 'What the system has written about the card')}>
      {#if l.cut}<p class="cut small muted">{t(`Faltan ${l.cut} líneas de las más antiguas: primero se quitan las normales`, `${l.cut} of the oldest lines are left out: the normal ones go first`)}</p>{:else if !l.whole && l.lines.length}<p class="cut small muted">{t('Faltan líneas de este arranque: ya no se guardan o no se han podido leer', 'Some lines of this start are missing: they are no longer kept, or could not be read')}</p>{/if}
      <ol>
        {#each shown as { x, m, again, day }, i (i)}
          {#if day}<li class="day">{day}</li>{/if}
          <li class={['line', x.level, { harmless: m?.harmless }]}>
            <span class="when num">{x.t ? clock.format(x.t) : ''}</span>
            <span class="who">{names[x.source]()}</span>
            <span class="text"
              ><span class="visually-hidden">{levels[x.level]()}. </span>{words(x)}{#if x.vf}<span class="vf"><i style:background={vfColor(x.vf)}></i>{part(x.vf)}</span>{/if}{#if x.count}<span class="times num" title={until(x)}>× {x.count}</span>{/if}</span
            >
            {#if explain && !again && !x.own}
              {#if m}
                <span class="means">{tx(m.text)}{#if m.harmless && x.level !== 'ok'}{' '}<b>{t('No es un problema.', 'It is not a problem.')}</b>{/if}{' '}{@render advice(m, x.unsure)}</span>
              {:else if x.level !== 'ok'}
                <span class="means unknown">{stranger}</span>
              {/if}
            {/if}
          </li>
        {:else}
          <li class="none">
            {#if filtered && l.lines.length}
              <p>{t('No hay líneas así', 'There are no lines like that')}</p>
              <button class="btn small" onclick={clear}>{t('Quitar los filtros', 'Clear the filters')}</button>
            {:else if unread}
              <p>{tx(unread)}</p>
            {:else if l.more}
              <p>{t('Todavía se está leyendo', 'It is still being read')}</p>
            {:else if !l.whole}
              <p>{t('No hay nada sobre esta tarjeta en lo que se ha podido leer de este arranque', 'There is nothing about this card in what could be read of this start')}</p>
            {:else}
              <p>{t('El sistema no ha escrito nada sobre esta tarjeta en este arranque', 'The system has written nothing about this card in this start')}</p>
            {/if}
          </li>
        {/each}
      </ol>
      {#if l.more && l.lines.length}<p class="cut small muted">{t('Faltan las últimas líneas: todavía se están leyendo', 'The last lines are missing: they are still being read')}</p>{/if}
    </div>
  </section>

  <details class="origin">
    <summary>{t('De dónde salen estas líneas', 'Where these lines come from')}</summary>
    <div class="stack tight">
      <p>{t('Solo se muestran las que tienen que ver con esta tarjeta, el bus en el que está y las máquinas que la usan. Para verlas todas, en un terminal del host:', 'Only those to do with this card, the bus it is on and the machines that use it are shown. To see them all, on a terminal of the host:')}</p>
      <dl>
        {#each l.sources as s (s.id)}
          {#if s.command || s.reason.es}<div><dt>{names[s.id]()}</dt><dd>{#if s.command}<code>{s.command}</code>{/if} {tx(s.reason)}</dd></div>{/if}
        {/each}
      </dl>
      <p>{silent}</p>
      {#if l.boots.length === 1}<p>{t('Este sistema solo guarda el arranque actual. Para conservar también los anteriores, que es donde queda el rastro de un cuelgue:', 'This system only keeps the current start. To keep the earlier ones too, which is where a hang leaves its trace:')} <code>mkdir -p /var/log/journal && systemctl restart systemd-journald</code></p>{/if}
    </div>
  </details>
{:else if !logs.error}
  <div class="panel waiting" aria-busy="true"><p class="muted">{t('Leyendo los registros del sistema', 'Reading the logs of the system')}</p></div>
{/if}

<style>
  .found {
    gap: 8px;
  }
  .found.calm {
    padding-block: 12px;
  }
  .found ul {
    padding: 0;
    list-style: none;
  }
  .found li {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 10px;
  }
  .found li > :global(svg) {
    margin-top: 3px;
    color: var(--warning-ink);
  }
  .found .serious > :global(svg) {
    color: var(--critical);
  }
  .found .doubt > :global(svg) {
    color: var(--ink-3);
  }
  .found .rest {
    display: block;
    padding-left: 26px;
  }
  .fine {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .fine :global(svg) {
    color: var(--good);
  }
  .filters {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
  }
  .filters p {
    flex: 1 0 100%;
  }
  .filters .segmented {
    margin-left: auto;
  }
  .filters .segmented span {
    color: var(--ink-3);
  }
  .filters select {
    width: auto;
    max-width: 220px;
  }
  .search {
    flex: 1 1 140px;
    max-width: 240px;
  }
  .log {
    padding: 0;
    overflow: hidden;
  }
  .head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px 16px;
    padding: 10px 12px 10px 15px;
    border-bottom: 1px solid var(--line);
  }
  .check {
    display: flex;
    align-items: center;
    gap: 8px;
    cursor: pointer;
  }
  .live::before {
    content: '';
    display: inline-block;
    width: 7px;
    height: 7px;
    margin-right: 6px;
    border-radius: 50%;
    background: var(--good);
  }
  .pane {
    height: max(360px, calc(100vh - 330px));
    max-height: 1100px;
    /* What only a screen reader sees is measured from here, and not from the page. */
    position: relative;
    overflow: auto;
    overscroll-behavior: contain;
    font: 12px/18px var(--mono);
  }
  .pane:focus-visible {
    outline-offset: -2px;
  }
  ol {
    margin: 0;
    padding: 0 0 8px;
    list-style: none;
  }
  .day {
    position: sticky;
    top: 0;
    z-index: 1;
    padding: 6px 15px;
    border-bottom: 1px solid var(--line);
    background: var(--sunken);
    color: var(--ink-2);
    font: 500 12px/18px var(--sans);
  }
  .day::first-letter {
    text-transform: uppercase;
  }
  .line {
    display: grid;
    grid-template-columns: 62px 68px minmax(0, 1fr);
    gap: 0 12px;
    padding: 2px 12px;
    border-left: 3px solid transparent;
  }
  .line:hover {
    background: var(--hover);
  }
  .when,
  .who {
    color: var(--ink-3);
  }
  .who {
    font-family: var(--sans);
  }
  .text {
    overflow-wrap: anywhere;
  }
  .ok .text,
  .harmless .text {
    color: var(--ink-2);
  }
  .line.info:not(.harmless) {
    border-color: var(--accent);
  }
  .line.warn {
    border-color: var(--warning);
    background: color-mix(in srgb, var(--warning) var(--tint, 9%), transparent);
  }
  .line.serious {
    border-color: var(--critical);
    background: color-mix(in srgb, var(--critical) var(--tint, 7%), transparent);
  }
  .warn .text {
    color: var(--warning-ink);
  }
  .serious .text {
    color: var(--critical-ink);
  }
  :global(:root[data-theme='dark']) .line {
    --tint: 13%;
  }
  .vf,
  .times {
    margin-left: 8px;
    padding: 0 6px;
    border: 1px solid var(--line);
    border-radius: 5px;
    background: var(--surface);
    color: var(--ink-2);
    font: 500 11px/16px var(--sans);
    white-space: nowrap;
  }
  .vf i {
    display: inline-block;
    width: 7px;
    height: 7px;
    margin-right: 5px;
    border-radius: 2px;
  }
  .means {
    grid-column: 3;
    margin-bottom: 4px;
    color: var(--ink-2);
    font: 13px/18px var(--sans);
  }
  .means b {
    font-weight: 540;
  }
  .unknown {
    color: var(--ink-3);
  }
  .none,
  .cut {
    padding: 8px 15px;
    font-family: var(--sans);
  }
  .none {
    display: grid;
    justify-items: start;
    gap: 8px;
    padding: 24px 15px;
    font-size: 14px;
  }
  .origin dl {
    display: grid;
    gap: 6px;
  }
  .origin dl > div {
    display: grid;
    grid-template-columns: 90px minmax(0, 1fr);
    gap: 12px;
  }
  .origin dt {
    color: var(--ink-2);
  }
  .waiting {
    display: grid;
    place-items: center;
    min-height: 240px;
  }
  /* With room, what it means goes beside what it says. */
  @container page (min-width: 960px) {
    .explain .line {
      grid-template-columns: 62px 68px minmax(0, 1.15fr) minmax(0, 1fr);
      gap: 0 16px;
    }
    .means {
      grid-column: 4;
      margin: 0;
    }
  }
  @container page (max-width: 640px) {
    .line {
      grid-template-columns: 58px minmax(0, 1fr);
      gap: 0 8px;
      padding: 3px 8px;
    }
    .who {
      display: none;
    }
    .means {
      grid-column: 2;
    }
    .filters label,
    .filters select,
    .search {
      flex: 1 1 100%;
      width: 100%;
      max-width: none;
    }
    .filters .segmented {
      width: 100%;
      margin-left: 0;
    }
    .pane {
      height: 70vh;
    }
  }
</style>
