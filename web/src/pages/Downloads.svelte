<script lang="ts">
  import { api, post } from '../lib/api'
  import { app, resource } from '../lib/app.svelte'
  import { day, listed, num, size, when } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { DownloadMode, Downloads, GuestDriver, Look, Missing, Source } from '../lib/types'
  import Copy from '../ui/Copy.svelte'
  import Help from '../ui/Help.svelte'
  import Icon from '../ui/Icon.svelte'
  import Mark from '../ui/Mark.svelte'
  import Notice from '../ui/Notice.svelte'
  import Page from '../ui/Page.svelte'
  import Pill from '../ui/Pill.svelte'

  const all = resource<Downloads>(() => (void app.looked, 'downloads'))
  const sources = resource<Source[]>(() => (void app.looked, 'firmware/sources'))
  const d = $derived(all.value)
  const intel = $derived(d?.looks.find((l) => l.id === 'intel'))
  const whole = $derived((d?.vms ?? []).filter((v) => v.whole))
  const offered = $derived((d?.drivers ?? []).filter((x) => x.for.length || x.have))
  const others = $derived((d?.drivers ?? []).filter((x) => !offered.includes(x)))
  const modes = $derived<[DownloadMode, string][]>([
    ['auto', t('Descarga automática', 'Auto-download')],
    ['notify', t('Solo avisar', 'Notify only')],
    ['off', t('Desactivado', 'Off')],
  ])
  /** A VM cannot reach this machine by the name that only means "here". */
  const here = $derived(['localhost', '127.0.0.1', '[::1]'].includes(location.hostname))

  async function act(f: () => Promise<unknown>): Promise<boolean> {
    try {
      await f()
      await all.reload()
      return true
    } catch (e) {
      app.fail(e)
      return false
    }
  }
  const set = (v: { downloads?: DownloadMode; intelNews?: boolean }) => act(() => api('PUT', 'config/settings', v))
  const share = (x: GuestDriver, yes: boolean) => act(() => api(yes ? 'POST' : 'DELETE', `downloads/drivers/${x.id}/link`))
  function drop(x: GuestDriver) {
    if (confirm(t(`¿Borrar el driver ${x.name} de Cefiro?`, `Delete the driver ${x.name} from Cefiro?`))) act(() => api('DELETE', `downloads/drivers/${x.id}`))
  }

  const mark = (l: Look) => (l.status === 'ok' ? 'ok' : l.status ? 'warn' : 'info')
  const said = (l: Look) =>
    ({
      '': t('Todavía no ha mirado', 'It has not looked yet'),
      ok: l.found.length ? t(`Novedades: ${listed(l.found.slice(-3))}`, `New: ${listed(l.found.slice(-3))}`) : t('Sin novedades', 'Nothing new'),
      unreachable: t('El servidor no responde', 'The server does not answer'),
      refused: t('El servidor ha rechazado la petición', 'The server rejected the request'),
      failed: t('No se ha podido comprobar', 'It could not be checked'),
    })[l.status]
  function progress(i: Missing) {
    const steps = app.jobs[i.job ?? '']?.steps ?? []
    return { p: steps.find((s) => s.status === 'running')?.progress ?? 0, name: tx(steps.find((s) => s.status === 'running')?.title) }
  }
  const state = (i: Missing) =>
    ({
      next: t('Cefiro lo descargará en unos minutos', 'Cefiro will download it in a few minutes'),
      running: progress(i).name || t('Descargando', 'Downloading'),
      waiting: tx(i.say),
      failed: `${tx(i.say)}${i.again ? t(' Lo intentará otra vez mañana.', ' It will try again tomorrow.') : ''}`,
      stopped: t('Has parado esta descarga', 'You stopped this download'),
      ask: '',
    })[i.status]
</script>

{#snippet get(kind: Missing['kind'], source: string, bytes: number)}
  <button class="btn small" disabled={app.planning} onclick={() => app.propose({ kind, source })}><Icon name="down" /> {t('Descargar', 'Download')} <span class="num">{size(bytes)}</span></button>
{/snippet}

{#snippet look(l: Look)}
  <Mark level={mark(l)} />
  <div>
    <p>{said(l)}{#if l.good && l.status === 'ok'}<span class="small muted num">, {when(l.good)}</span>{/if}</p>
    {#if l.status !== 'ok' && tx(l.error)}<p class="small muted">{tx(l.error)}{#if l.tried}{' '}<span class="num">({when(l.tried)})</span>{/if}</p>{/if}
  </div>
{/snippet}

{#snippet driver(x: GuestDriver)}
  <li class="item">
    <div class="stack tight">
      <div class="helped"><strong>{t('Driver de Intel', 'Intel driver')} <span class="num">{x.name}</span></strong><Help about={t(`Driver de Intel ${x.name}`, `Intel driver ${x.name}`)} text={tx(x.notes)} /></div>
      {#if x.for.length}<p class="small muted">{t(`Para ${listed(x.for)}`, `For ${listed(x.for)}`)}</p>{/if}
      {#if x.link}
        <Copy text={`${location.origin}/d/${x.link.code}`} />
        <p class="small muted">{t(`Ábrelo en la VM. Caduca el ${when(x.link.until)}.`, `Open it in the VM. It expires on ${when(x.link.until)}.`)} <button class="link" onclick={() => share(x, false)}>{t('Anularlo ya', 'Cancel it now')}</button></p>
        {#if here}<p class="small">{t(`En la VM, cambia «${location.hostname}» por la dirección de este equipo en tu red`, `In the VM, replace “${location.hostname}” with the address of this machine on your network`)}</p>{/if}
      {/if}
    </div>
    <div class="row">
      {#if x.have}
        {#if !x.link}<button class="btn small" onclick={() => share(x, true)}>{t('Enlace para la VM', 'Link for the VM')}</button>{/if}
        <button class="btn quiet small" onclick={() => drop(x)} aria-label={t(`Borrar el driver ${x.name}`, `Delete the driver ${x.name}`)}><Icon name="trash" /></button>
      {:else if !d?.missing.some((m) => m.id === x.id)}{@render get('driver.fetch', x.id, x.bytes)}{/if}
    </div>
  </li>
{/snippet}

<Page icon="downloads" title={t('Descargas', 'Downloads')} help={t('Cefiro busca firmware y drivers para tus tarjetas y los deja preparados. No instala nada ni escribe en las tarjetas: eso lo decides tú después.', 'Cefiro looks for firmware and drivers for your cards and leaves them ready. It installs nothing and writes nothing to the cards: you decide that later.')}>
  {#if all.error}<Notice level="danger" title={all.error} />{/if}
  {#if d}
    <div class="top-grid">
    <section class="panel stack">
      <div class="row between">
        <div class="helped">
          <h2>{t('Novedades', 'News')}</h2>
          <Help about={t('Novedades', 'News')}>
            <p>{t('Cefiro mira solo, una vez al día, si ha salido algo nuevo, y comprueba quién lo firma. Si se queda sin respuesta, lo intenta otra vez en una o dos horas. Descarga lo que encaja con tus tarjetas, en cualquiera de los perfiles de Firmware.', 'Once a day, Cefiro looks by itself for anything new and checks who signed it. If it gets no answer, it tries again in an hour or two. It downloads what suits your cards, for any of the profiles on Firmware.')}</p>
            <p>{t('Pregunta a fwupd.org y descarga de ahí y de downloadmirror.intel.com. Esos servidores ven la dirección de tu conexión y la versión de Cefiro, y nada de tu equipo.', 'It asks fwupd.org, and downloads from there and from downloadmirror.intel.com. Those servers see the address of your connection and the version of Cefiro, and nothing about your machine.')}</p>
          </Help>
        </div>
        <div class="segmented" role="group" aria-label={t('Lo que hace Cefiro por su cuenta', 'What Cefiro does by itself')}>
          {#each modes as [v, name] (v)}<button aria-pressed={d.mode === v} onclick={() => set({ downloads: v })}>{name}</button>{/each}
        </div>
      </div>
      {#if d.mode === 'off'}
        <p class="muted">{t('La búsqueda automática está desactivada. Puedes descargar los archivos que falten manualmente.', 'Automatic checks are off. You can download missing files manually.')}</p>
      {:else}
        <ul class="rows">
          <li class="look"><span>{t('Firmware', 'Firmware')} <span class="small muted">LVFS</span></span>{#if d.looks[0]}{@render look(d.looks[0])}{/if}</li>
          <li class="look">
            <span class="helped">
              <label class="tick"><input type="checkbox" checked={intel?.on} onchange={async (e) => { const box = e.currentTarget; if (!(await set({ intelNews: box.checked }))) box.checked = !!intel?.on }} /> {t('Drivers de Intel', 'Intel drivers')}</label>
              <Help about={t('Drivers de Intel', 'Intel drivers')} text={t('Los instaladores de Windows de Intel traen firmware dentro. Con esto, Cefiro mira en la lista de Intel (dsadata.intel.com) si hay uno nuevo con imágenes que no conoce. Viene apagado porque las condiciones de esa web limitan las consultas automáticas.', 'Intel’s Windows installers bring firmware inside. With this, Cefiro checks on Intel’s list (dsadata.intel.com) whether there is a new one with images it does not know. It comes turned off because the terms of that site restrict automatic queries.')} />
            </span>
            {#if intel?.on}{@render look(intel)}{/if}
          </li>
        </ul>
      {/if}
    </section>

    <section class="panel stack">
      <h2>{t('Para tus tarjetas', 'For your cards')}</h2>
      {#if d.missing.length}
        <ul class="rows">
          {#each d.missing as i (i.id)}
            {const run = $derived(progress(i))}
            <li class="item">
              <div class="stack tight">
                <div class="helped">
                  <strong>{i.name}</strong>
                  {#if i.golden}<Pill tone="accent">Golden</Pill>{/if}
                  <Help about={i.name}><p>{tx(i.why)}</p>{#if tx(i.notes)}<p>{tx(i.notes)}</p>{/if}</Help>
                </div>
                {#if state(i)}<p class="small muted">{state(i)}</p>{/if}
                {#if i.status === 'running'}<div class="row bar"><progress max="1" value={run.p} aria-label={i.name}></progress><span class="num small">{num(run.p * 100)} %</span></div>{/if}
              </div>
              {#if i.status === 'running'}<button class="btn small" onclick={() => act(() => post(`jobs/${i.job}/cancel`))}>{t('Parar', 'Stop')}</button>
              {:else if i.status === 'next'}<span class="small muted num">{size(i.bytes)}</span>
              {:else}{@render get(i.kind, i.id, i.bytes)}{/if}
            </li>
          {/each}
        </ul>
      {:else}<p class="row"><Mark level="ok" /> {t('Todo descargado', 'Everything downloaded')} <a href="#/firmware">{t('Ver en Firmware', 'See on Firmware')}</a></p>{/if}
      {#if sources.value?.length}
        <details class="more">
          <summary>{t('Todos los paquetes de firmware', 'Every firmware package')}</summary>
          <ul class="rows">
            {#each sources.value as s (s.id)}
              <li class="item">
                <div>
                  <div class="helped"><strong>{s.name}</strong>{#if s.golden}<Pill tone="accent">Golden</Pill>{/if}{#if s.late}<Pill>{t('Posterior a esta versión de Cefiro', 'Newer than this version of Cefiro')}</Pill>{/if}<Help about={s.name} text={tx(s.notes)} /></div>
                  <p class="small muted num">{[s.date && day(s.date), size(s.bytes)].filter(Boolean).join(' · ')}</p>
                  {#if s.odd}<p class="small">{s.odd === 1 ? t('Trae 1 imagen que esta versión de Cefiro no entiende', 'It has 1 image that this version of Cefiro does not understand') : t(`Trae ${s.odd} imágenes que esta versión de Cefiro no entiende`, `It has ${s.odd} images that this version of Cefiro does not understand`)}</p>{/if}
                </div>
                {#if s.have}<span class="row small muted"><Icon name="ok" /> {t('Descargado', 'Downloaded')}</span>{:else}{@render get('firmware.fetch', s.id, s.bytes)}{/if}
              </li>
            {/each}
          </ul>
        </details>
      {/if}
    </section>
    </div>

    {#if offered.length || d.vms.length}
      <section class="panel stack">
        <div class="helped">
          <h2>{t('Para tus VM con Windows', 'For your Windows VMs')}</h2>
          <Help about={t('Para tus VM con Windows', 'For your Windows VMs')} text={t('El instalador de Intel, sin tocar, para pasarlo a las VM que usan una partición. Cefiro no lo ejecuta. El enlace sirve un día, y quien lo tenga puede descargar este archivo y nada más.', 'Intel’s installer, untouched, to hand it to the VMs that use a partition. Cefiro does not run it. The link is good for one day, and whoever has it can download this file and nothing else.')} />
        </div>
        {#if whole.length}
          {const names = $derived(listed([...new Set(whole.map((v) => v.name))]))}
          <Notice level="warn" title={t(`El instalador de Intel puede cambiar el firmware desde ${names}`, `Intel’s installer may change the firmware from ${names}`)} help={t('Por eso Cefiro no le ofrece ningún driver.', 'That is why Cefiro offers it no driver.')}>
            <p>{t('Tiene la tarjeta entera: el instalador actualiza el firmware sin preguntar y puede quitar particiones.', 'It has the whole card: the installer updates the firmware without asking and can remove partitions.')}</p>
          </Notice>
        {/if}
        {#if offered.length}<ul class="rows">{#each offered as x (x.id)}{@render driver(x)}{/each}</ul>{/if}
        {#if others.length}
          <details class="more"><summary>{t('Otras versiones', 'Other versions')}</summary><ul class="rows">{#each others as x (x.id)}{@render driver(x)}{/each}</ul></details>
        {/if}
      </section>
    {/if}

    <section class="panel stack">
      <div class="helped">
        <h2>{t('Paquetes del sistema', 'System packages')}</h2>
        <Help about={t('Paquetes del sistema', 'System packages')}>
          <p>{t('El driver de la tarjeta en el host (xe) va dentro del kernel, y en cada arranque le carga unos archivos. Los actualiza tu sistema, no Cefiro.', 'The driver of the card on the host (xe) is part of the kernel, and at every boot it loads some files into it. Your system updates them, not Cefiro.')}</p>
          {#if !d.system.newer}<p>{tx(d.system.how)}</p>{/if}
        </Help>
      </div>
      <ul class="rows">
        <li class="pack"><span>Kernel</span><span class="mono">{d.system.kernel}</span></li>
        {#if d.system.separate}<li class="pack"><span>{t('xe de Intel, aparte del kernel', 'Intel’s xe, apart from the kernel')}</span><span class="mono">{d.system.separate}</span></li>{/if}
        {#each d.system.packages as p (p.name)}
          <li class="pack"><span class="mono">{p.name}</span><span class="row"><span class="mono">{p.installed}</span>{#if p.candidate && p.candidate !== p.installed}<span aria-label={t('pasa a', 'becomes')}>→</span> <span class="mono">{p.candidate}</span> <Pill tone="accent">{t('Nueva versión', 'Newer version')}</Pill>{/if}</span></li>
        {/each}
      </ul>
      {#if d.system.newer}
        <p>{tx(d.system.how)}</p>
        {#each d.system.commands as c (c)}<Copy text={c} />{/each}
      {/if}
    </section>
  {:else if all.loading}<p class="muted">{t('Leyendo…', 'Reading…')}</p>{/if}
</Page>

<style>
  @container page (max-width: 430px) {
    .segmented {
      display: grid;
      width: 100%;
    }
  }
  .top-grid {
    display: grid;
    gap: 16px;
    align-items: stretch;
  }
  .top-grid > .panel {
    align-content: start;
  }
  @container page (min-width: 1040px) {
    .top-grid {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
  .look {
    display: grid;
    grid-template-columns: 168px 16px minmax(0, 1fr);
    gap: 4px 12px;
  }
  .tick {
    display: flex;
    align-items: center;
    gap: 12px;
    cursor: pointer;
  }
  .item {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    align-items: center;
    gap: 8px 24px;
  }
  .item .helped {
    flex-wrap: wrap;
  }
  .pack {
    display: grid;
    grid-template-columns: 240px minmax(0, 1fr);
    gap: 4px 24px;
  }
  .bar {
    flex-wrap: nowrap;
    max-width: 480px;
  }
  .bar span {
    white-space: nowrap;
  }
  .more[open] > summary {
    margin-bottom: 12px;
  }
  @container page (max-width: 760px) {
    .look {
      grid-template-columns: 16px minmax(0, 1fr);
    }
    .look > :first-child {
      grid-column: 1 / -1;
    }
    .item,
    .pack {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
