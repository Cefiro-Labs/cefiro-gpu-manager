<script lang="ts">
  import { app, resource } from '../lib/app.svelte'
  import { gb, modeName, mostly, num } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { FirmwareState, GPU } from '../lib/types'
  import { assigned, busiest, memorySplit, userName } from '../lib/vf'
  import Help from './Help.svelte'
  import Pill from './Pill.svelte'
  import Strip from './Strip.svelte'

  let { g }: { g: GPU } = $props()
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
    return n === 1 ? t('1 actualización que no quita nada', '1 update that takes nothing away') : t(`${n} actualizaciones que no quitan nada`, `${n} updates that take nothing away`)
  })
  const code = $derived(fw?.parts?.find((p) => p.component === 'fwcode')?.version)
</script>

<section class="panel">
  <header>
    <h2>{g.model} <span class="muted">{g.board}</span></h2>
    <p class="small muted"><span class="mono">{g.bdf}</span> · {gb(g.vramBytes)} · {g.link.speed ? `PCIe ${g.link.speed} x${g.link.width}` : 'PCIe'} · {g.driver ? t(`driver ${g.driver}`, `${g.driver} driver`) : t('sin driver', 'no driver')}</p>
  </header>

  <div class="part">
    <Strip segments={memorySplit(g, live)} label={t('Reparto de la memoria de vídeo', 'How the video memory is split')} height={104} gib={sized ? (g.sriov.usableVram || g.vramBytes) / 2 ** 30 : undefined} />
    <div class="helped under">
      <p class="small muted">
        {#if g.vfs.length}
          {t(`${g.vfs.length} de ${g.totalVfs} particiones posibles`, `${g.vfs.length} of ${g.totalVfs} possible partitions`)}
        {:else if g.driver === 'xe' && g.totalVfs && g.sriov.supported}
          {t(`Sin repartir, admite hasta ${g.totalVfs} particiones`, `Not split, takes up to ${g.totalVfs} partitions`)}
        {:else if g.driver === 'xe'}
          {tx(g.sriov.reason)}
        {:else}
          {t('Mientras no use el driver xe, la tarjeta no se puede repartir ni medir desde el host', 'Until it uses the xe driver, the card can be neither split nor measured from the host')}
        {/if}
      </p>
      {#if g.vfs.length && sized}<Help about={t('Reparto de la memoria de vídeo', 'How the video memory is split')} text={t('Cada bloque es tan ancho como su memoria y se llena con lo que trabaja.', 'Each block is as wide as its memory and fills up with the work it does.')} />{/if}
    </div>
  </div>

  <div class={['lower', live && 'both']}>
  {#if live}
    <div class="part stack">
      <dl class="figures">
        <div>
          <dt>{t('Uso', 'Load')}</dt>
          <dd>{load === undefined ? '–' : `${num(load)} %`}</dd>
          {#if engine && engine.pct >= 0.5}<dd class="ref">{mostly(engine.class)}</dd>{/if}
        </div>
        <div>
          <dt>{t('Temperatura', 'Temperature')}{#if temp.pkg?.stale}{' '}({t('puede ser antigua', 'may be old')}){/if}</dt>
          <dd>{temp.pkg ? `${num(temp.pkg.c)} °C` : '–'}</dd>
          {#if temp.vram}<dd class="ref">{t(`memoria a ${num(temp.vram.c)} °C`, `memory at ${num(temp.vram.c)} °C`)}{#if temp.vram.stale && !temp.pkg?.stale}{' '}({t('puede ser antigua', 'may be old')}){/if}</dd>{/if}
        </div>
        <div>
          <dt>{t('Consumo', 'Power')}</dt>
          <dd>{live.power.card !== null ? `${num(live.power.card, live.power.card < 10 ? 1 : 0)} W` : '–'}</dd>
          {#if live.power.cap}<dd class="ref">{t(`límite ${num(live.power.cap)} W`, `limit ${num(live.power.cap)} W`)}</dd>{/if}
        </div>
        <div>
          <dt>{t('Ventilador', 'Fan')}</dt>
          <dd>{live.fans?.[0] ? `${num(live.fans[0].rpm)} rpm` : '–'}</dd>
          {#if live.fans && live.fans.length > 1}<dd class="ref">{live.fans.slice(1).map((f) => `${num(f.rpm)} rpm`).join(', ')}</dd>{/if}
        </div>
      </dl>
      {#if live.mode === 'silent'}
        <p class="small muted">{t('La tarjeta no contesta, o se está escribiendo su firmware', 'The card does not answer, or its firmware is being written')}</p>
      {:else if live.mode === 'asleep' || live.mode === 'idle'}
        {const [now, why] = $derived(
          live.mode === 'asleep'
            ? [t('La tarjeta está dormida', 'The card is asleep'), t('No se le pregunta nada para no despertarla.', 'It is left alone so as not to wake it.')]
            : [t('La tarjeta está en reposo', 'The card is idle'), t('Se lee muy de vez en cuando para que pueda bajar el consumo.', 'It is read only now and then so that it can save power.')],
        )}
        <div class="helped"><p class="small muted">{now}</p><Help about={now} text={why} /></div>
      {/if}
    </div>
  {/if}

  <dl class="part facts">
    <div>
      <dt>Firmware</dt>
      <dd>
        {#if fw?.parts?.length}
          <span class="row">{code ? t(`Versión ${code}`, `Version ${code}`) : t('Leído', 'Read')}{#if fw.profile?.golden}<Pill tone="accent">Golden</Pill>{/if}</span>
        {:else if fw}<span class="muted">{tx(fw.reason)}</span>{#if fw.profile?.golden}<Pill tone="accent">Golden</Pill>{/if}{:else}…{/if}
        {#if fw}<a href="#/firmware" onclick={() => app.choose(g.bdf)}>{offer}</a>{/if}
      </dd>
    </div>
    <div>
      <dt>{t('Al arrancar', 'At boot')}</dt>
      <dd>
        {#if boot}<span>{modeName(boot.now)}</span>{#if boot.next !== boot.now}<span class="muted">{t('Tras reiniciar:', 'After a reboot:')} {modeName(boot.next)}</span>{/if}{:else}–{/if}
        <a href="#/boot" onclick={() => app.choose(g.bdf)}>{t('Cambiar', 'Change')}</a>
      </dd>
    </div>
    <div>
      <dt>{t('Quién la usa', 'Who uses it')}</dt>
      <dd>
        {#each users as x}<span class="who" style:--c={x.color}><span>{userName(x.u)}{#if !x.u.running}{' '}<span class="muted">{t('apagada', 'off')}</span>{/if}</span></span>{:else}<span class="muted">{t('Nadie ahora mismo', 'Nobody right now')}</span>{/each}
      </dd>
    </div>
  </dl>
  </div>
</section>

<style>
  .panel {
    padding: 0;
  }
  header,
  .part {
    padding: var(--pad);
  }
  header {
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    align-items: baseline;
    gap: 0 16px;
    padding-block: 16px;
  }
  h2 {
    font-size: 18px;
    letter-spacing: -0.4px;
  }
  /* The card itself comes right under its name. */
  header + .part {
    padding-top: 0;
  }
  .lower > * {
    border-top: 1px solid var(--line);
  }
  /* What it is doing and how it is set up, side by side where they fit. */
  @container page (min-width: 1400px) {
    .both {
      display: grid;
      grid-template-columns: 5fr 4fr;
    }
    .both > .facts {
      border-left: 1px solid var(--line);
    }
  }
  .under {
    margin-top: 8px;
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
    .facts dd a {
      padding-block: 6px;
    }
  }
  @container page (max-width: 760px) {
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
