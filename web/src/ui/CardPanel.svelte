<script lang="ts">
  import { get } from '../lib/api'
  import { app, resource } from '../lib/app.svelte'
  import { gb, modeName, mostly, num } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { FirmwareState, GPU, History } from '../lib/types'
  import { assigned, busiest, cardName, memorySplit, userName } from '../lib/vf'
  import Icon from './Icon.svelte'
  import Trend from './Trend.svelte'
  import Help from './Help.svelte'
  import Pill from './Pill.svelte'
  import Strip from './Strip.svelte'

  let { g }: { g: GPU } = $props()
  const id = $props.id()
  const name = $derived(cardName(g, app.state?.gpus))
  const bdf = $derived(g.bdf)
  const firmware = resource<FirmwareState>(() => `gpus/${bdf}/firmware`)
  const fw = $derived(firmware.value)
  const s = $derived(app.samples[g.bdf])
  const live = $derived(s && s.mode !== 'off' ? s : undefined)
  const boot = $derived(app.state?.boot.cards?.find((c) => c.bdf === g.bdf))
  const temp = $derived(Object.fromEntries((s?.temps ?? []).map((x) => [x.key, x])))
  /** The drawing is only to scale when the size of every partition is known. */
  const sized = $derived(g.vfs.every((v) => v.vram >= 0))
  /** Also the machines that are off: they will take it when they start. */
  const users = $derived(assigned(g).filter((x) => x.u.running || x.u.kind === 'vm'))
  const engine = $derived(busiest(s?.engines))
  /** At rest it is nothing. A card at work that does not say how much is another thing. */
  const load = $derived(engine?.pct ?? (s?.mode === 'idle' || s?.mode === 'asleep' ? 0 : undefined))
  const updates = $derived(((fw?.presets?.find((p) => p.recommended) ?? fw?.presets?.[0])?.parts ?? []).filter((p) => p.status === 'change' && p.component !== 'fwdata'))
  /** What the link to them promises. */
  const offer = $derived.by(() => {
    const n = updates.length
    if (!n) return t('Ver el firmware', 'See the firmware')
    if (updates.some((p) => tx(p.loss))) return n === 1 ? t('1 actualización', '1 update') : t(`${n} actualizaciones`, `${n} updates`)
    return n === 1 ? t('1 actualización sin pérdidas previstas', '1 update with no expected losses') : t(`${n} actualizaciones sin pérdidas previstas`, `${n} updates with no expected losses`)
  })
  const code = $derived(fw?.parts?.find((p) => p.component === 'fwcode')?.version)

  // Read only the stored history, only for a visible strip with room for it.
  // The numbers still come directly from the stream.
  let visible = $state(false)
  let width = $state(0)
  let hidden = $state(document.hidden)
  let history = $state.raw<History | null>(null)
  function observe(node: HTMLElement) {
    const observer = new IntersectionObserver(([entry]) => (visible = !!entry?.isIntersecting))
    observer.observe(node)
    return () => {
      observer.disconnect()
      visible = false
    }
  }
  const trends = $derived(visible && !hidden && width >= 900 && app.online && live?.mode === 'live')
  $effect(() => {
    if (!trends) return
    let done = false
    let timer: number
    async function read() {
      const h = await get<History>(`gpus/${bdf}/history?minutes=5`).catch(() => null)
      if (done) return
      history = h
      timer = window.setTimeout(read, 15000)
    }
    void read()
    return () => {
      done = true
      clearTimeout(timer)
      history = null
    }
  })
  const first = $derived(history ? Math.floor(history.from / history.step) : 0)
  // Load is the busiest engine at each instant, not necessarily the same engine throughout.
  const activity = $derived.by(() => {
    const engines = Object.entries(history?.series ?? {}).filter(([key]) => key.startsWith('engine.'))
    return engines[0]?.[1].map((_, i) => {
      const values = engines.map(([, v]) => v[i]).filter((n) => n != null)
      return values.length ? Math.max(...values) : null
    })
  })
</script>

<svelte:document onvisibilitychange={() => (hidden = document.hidden)} />

<section class="panel" aria-labelledby={id}>
  <header>
    <div class="identity">
      <h2 {id}>{g.model} <span class="muted">{g.board}</span></h2>
      <p class="spec small muted">
        <span><span class="mono">{g.bdf}</span> · {gb(g.vramBytes)}</span>
        <span>{g.link.speed ? `PCIe ${g.link.speed} ×${g.link.width}` : 'PCIe'} · {g.driver ? t(`driver ${g.driver}`, `${g.driver} driver`) : t('sin driver', 'no driver')}</span>
      </p>
    </div>
    {#if live}
      <div class="row">
        <span class="small muted window">{t('Gráficas de los últimos 5 min', 'Charts for the last 5 min')}</span>
        <a class="btn small" href="#/monitor" aria-label={`Monitor · ${name}`} onclick={() => app.choose(g.bdf)}><Icon name="monitor" />Monitor</a>
      </div>
    {/if}
  </header>

  {#if live}
    <div class="part stack">
      <dl class="figures" {@attach observe} bind:clientWidth={width}>
        <div>
          <dt>{t('Uso', 'Load')}</dt>
          <dd>{load === undefined ? '–' : `${num(load)} %`}{#if load !== undefined}<Trend values={activity} {first} />{/if}</dd>
          {#if engine && engine.pct >= 0.5}<dd class="ref">{mostly(engine.class)}</dd>{/if}
        </div>
        <div>
          <dt>{t('Temperatura', 'Temperature')}{#if temp.pkg?.stale}{' '}({t('puede ser antigua', 'may be old')}){/if}</dt>
          <dd>{temp.pkg ? `${num(temp.pkg.c)} °C` : '–'}{#if temp.pkg && !temp.pkg.stale}<Trend values={history?.series['temp.pkg']} {first} heat />{/if}</dd>
          {#if temp.vram}<dd class="ref">{t(`memoria a ${num(temp.vram.c)} °C`, `memory at ${num(temp.vram.c)} °C`)}{#if temp.vram.stale && !temp.pkg?.stale}{' '}({t('puede ser antigua', 'may be old')}){/if}</dd>{/if}
        </div>
        <div>
          <dt>{t('Consumo', 'Power')}</dt>
          <dd>{live.power.card !== null ? `${num(live.power.card, live.power.card < 10 ? 1 : 0)} W` : '–'}{#if live.power.card !== null}<Trend values={history?.series['power.card']} {first} heat />{/if}</dd>
          {#if live.power.cap}<dd class="ref">{t(`límite ${num(live.power.cap)} W`, `limit ${num(live.power.cap)} W`)}</dd>{/if}
        </div>
        <div>
          <dt>{t('Ventilador', 'Fan')}</dt>
          <dd>{live.fans?.[0] ? `${num(live.fans[0].rpm)} rpm` : '–'}{#if live.fans?.[0]}<Trend values={history?.series[`fan.${live.fans[0].n}`]} {first} />{/if}</dd>
          {#if live.fans && live.fans.length > 1}<dd class="ref">{live.fans.slice(1).map((f) => `${num(f.rpm)} rpm`).join(', ')}</dd>{/if}
        </div>
      </dl>
      {#if live.mode === 'silent'}
        <p class="small muted">{t('La tarjeta no contesta, o se está escribiendo su firmware', 'The card does not answer, or its firmware is being written')}</p>
      {/if}
    </div>
  {/if}

  <div class="part memory">
    <div class="row between">
      <div class="helped">
        <h3>{t('Memoria de vídeo', 'Video memory')}</h3>
        {#if g.vfs.length && sized}<Help about={t('Reparto de la memoria de vídeo', 'How the video memory is split')} text={t('El ancho de cada bloque representa su memoria. El porcentaje y el relleno indican el uso de la GPU.', 'Each block is as wide as its memory share. The percentage and fill show GPU load.')} />{/if}
      </div>
      {#if g.driver === 'xe' && g.totalVfs && g.sriov.supported}
        {const edit = $derived(g.vfs.length ? t('Editar particiones', 'Edit partitions') : t('Repartir', 'Split'))}
        <a class="small edit" href="#/partitions" aria-label={`${edit} · ${name}`} onclick={() => app.choose(g.bdf)}>{edit} <Icon name="arrow" size={15} /></a>
      {/if}
    </div>
    <p class="small muted">
      {#if g.vfs.length}
        {t(`${g.vfs.length} de ${g.totalVfs} particiones`, `${g.vfs.length} of ${g.totalVfs} partitions`)}
      {:else if g.driver === 'xe' && g.totalVfs && g.sriov.supported}
        {t(`Sin repartir · hasta ${g.totalVfs} particiones`, `Not split · up to ${g.totalVfs} partitions`)}
      {:else if g.driver === 'xe'}
        {tx(g.sriov.reason)}
      {:else}
        {t('Sin driver xe no se puede repartir ni medir desde el host', 'Without the xe driver it can be neither split nor measured from the host')}
      {/if}
    </p>
    {#if g.vfs.length || (g.driver === 'xe' && g.sriov.usableVram > 0)}
      <Strip segments={memorySplit(g, live)} label={t('Reparto de la memoria de vídeo', 'How the video memory is split')} height={84} legend gib={sized ? (g.sriov.usableVram || g.vramBytes) / 2 ** 30 : undefined} />
    {/if}
  </div>

  <dl class="part facts">
    <div>
      <dt>Firmware</dt>
      <dd>
        {#if fw?.parts?.length}
          <span class="row"><span>{code ? t(`Versión ${code}`, `Version ${code}`) : t('Leído', 'Read')}</span>{#if fw.profile?.golden}<Pill tone="accent">Golden</Pill>{/if}</span>
        {:else if fw}<span class="muted">{tx(fw.reason)}</span>{#if fw.profile?.golden}<Pill tone="accent">Golden</Pill>{/if}
        {:else if firmware.error}<span class="muted">{firmware.error}</span>
        {:else if !firmware.loading}<span class="muted">–</span>
        {:else}…{/if}
        {#if fw || firmware.error || !firmware.loading}<a href="#/firmware" aria-label={`${offer} · ${name}`} onclick={() => app.choose(g.bdf)}>{offer}</a>{/if}
      </dd>
    </div>
    <div>
      <dt>{t('Al arrancar', 'At boot')}</dt>
      <dd>
        {#if boot}<span>{modeName(boot.now)}</span>{#if boot.next !== boot.now}<span class="muted">{t('Tras reiniciar:', 'After a reboot:')} {modeName(boot.next)}</span>{/if}{:else}–{/if}
        <a href="#/boot" aria-label={`${t('Configurar arranque', 'Configure boot')} · ${name}`} onclick={() => app.choose(g.bdf)}>{t('Configurar arranque', 'Configure boot')}</a>
      </dd>
    </div>
    <div>
      <dt>{t('Quién la usa', 'Who uses it')}</dt>
      <dd>
        {#each users as x}<span class="who" style:--c={x.color}><span>{userName(x.u)}{#if !x.u.running}{' '}<span class="muted">{t('apagada', 'off')}</span>{/if}</span></span>{:else}<span class="muted">{t('Nadie ahora mismo', 'Nobody right now')}</span>{/each}
      </dd>
    </div>
  </dl>
</section>

<style>
  .panel {
    container: card / inline-size;
    padding: 0;
  }
  header,
  .part {
    padding: 16px var(--pad);
  }
  header {
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    align-items: center;
    gap: 8px 16px;
  }
  .panel:not(:has(:global(.trend))) .window {
    display: none;
  }
  .identity {
    display: grid;
    gap: 4px;
  }
  h2 {
    font-size: 19px;
    letter-spacing: -0.4px;
    overflow-wrap: anywhere;
  }
  .spec {
    display: flex;
    align-items: baseline;
    flex-wrap: wrap;
    gap: 0 14px;
  }
  .spec > span {
    position: relative;
  }
  .spec > span + span::before {
    content: '·';
    position: absolute;
    left: -9px;
  }
  .part {
    border-top: 1px solid var(--line);
  }
  .figures dt,
  .facts dt {
    font-weight: 500;
  }
  .figures dd:not(.ref) {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    white-space: nowrap;
    font-size: 26px;
    line-height: 36px;
  }
  .memory {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 12px;
  }
  .memory > p {
    margin-top: -10px;
  }
  .edit {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-weight: 540;
    text-decoration: none;
  }
  .edit:hover {
    text-decoration: underline;
  }
  .facts {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    padding-inline: 0;
  }
  .facts > div {
    padding: 0 var(--pad);
  }
  .facts > div + div {
    border-left: 1px solid var(--line);
  }
  .facts dt {
    margin-bottom: 8px;
    font-size: 13px;
    color: var(--ink-2);
  }
  .facts dd {
    display: grid;
    gap: 4px;
    justify-items: start;
  }
  .who {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .who::before {
    content: '';
    width: 4px;
    height: 16px;
    border-radius: 1px;
    background: var(--c);
    forced-color-adjust: none;
  }
  @media (pointer: coarse) {
    .edit,
    .facts dd a {
      padding-block: 6px;
    }
  }
  @container card (min-width: 680px) {
    .memory {
      grid-template-columns: auto minmax(0, 1fr) auto;
      gap: 12px;
      align-items: center;
    }
    .memory > .row {
      display: contents;
    }
    .memory > p {
      grid-area: 1 / 2;
      margin-top: 0;
    }
    .memory .edit {
      grid-area: 1 / 3;
    }
    .memory > :global(div:last-child:not(.row)) {
      grid-column: 1 / -1;
    }
  }
  @container card (max-width: 600px) {
    header {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      gap: 4px 8px;
    }
    .identity {
      display: contents;
    }
    .spec {
      grid-column: 1 / -1;
      grid-row: 2;
    }
    .spec > span + span::before {
      content: none;
    }
    h2 {
      font-size: 17px;
    }
    .memory > .row {
      gap: 6px;
    }
  }
  @container card (max-width: 760px) {
    .figures dd:not(.ref) {
      font-size: clamp(18px, 6.5cqi, 22px);
      line-height: 32px;
      white-space: normal;
    }
    .who {
      display: inline-flex;
    }
    .facts dd {
      display: flex;
      flex-wrap: wrap;
      align-items: baseline;
      gap: 6px 16px;
    }
    .facts dt {
      margin-bottom: 4px;
    }
    .facts {
      grid-template-columns: minmax(0, 1fr);
      gap: 16px;
      padding-block: 16px;
    }
    .facts > div + div {
      padding-top: 16px;
      border-top: 1px solid var(--line);
      border-left: 0;
    }
  }
</style>
