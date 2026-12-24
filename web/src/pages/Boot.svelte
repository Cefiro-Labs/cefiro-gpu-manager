<script lang="ts">
  import { app, resource } from '../lib/app.svelte'
  import { gb, modeName } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { Mode, Preset } from '../lib/types'
  import { later, misfit, userName, vfColor } from '../lib/vf'
  import Choice from '../ui/Choice.svelte'
  import Copy from '../ui/Copy.svelte'
  import Help from '../ui/Help.svelte'
  import Icon from '../ui/Icon.svelte'
  import Notice from '../ui/Notice.svelte'
  import Page from '../ui/Page.svelte'
  import Pill from '../ui/Pill.svelte'
  import Splits from '../ui/Splits.svelte'

  const g = $derived(app.gpu)
  const bdf = $derived(app.gpu?.bdf)
  const boot = $derived(app.state?.boot)
  const card = $derived(boot?.cards?.find((c) => c.bdf === g?.bdf))
  const service = $derived(boot?.service)
  let picked = $state<Mode | null>(null)
  const mode = $derived(picked ?? card?.next ?? 'xe')
  const profile = $derived(card?.profiles.find((p) => p.mode === mode))

  /** Options that the person has set apart from what the profile proposes. */
  let own = $state<Record<string, boolean>>({})
  /** Whether this machine has ever hung with the card, in the person's words. */
  let hung = $state<boolean | null>(null)
  let split = $state('')
  const wants = (o: { param: string; on: boolean }) => own[o.param] ?? (o.on || (o.param === 'pci=noats' && hung === true))
  const options = $derived((profile?.options ?? []).map((o) => ({ ...o, wanted: wants(o) })))
  const edits = $derived(Object.fromEntries(options.filter((o) => o.wanted !== o.set).map((o) => [o.param, o.wanted])))

  // What is picked lasts until it is applied or another card is chosen.
  $effect(() => {
    void app.applied('boot.mode', bdf)
    picked = null
    own = {}
    hung = null
    split = ''
  })

  const choosing = $derived(mode === 'sriov' && !!profile?.needsSplit && g?.driver === 'xe')
  const presets = resource<Preset[]>(() => (bdf && choosing ? `gpus/${bdf}/presets` : null))
  const blocked = $derived(!boot?.supported || !!profile?.blocked)
  const toApply = $derived(!!card && !blocked && !(choosing && !split) && (mode !== card.next || mode === 'sriov' || Object.keys(edits).length > 0))

  interface Option {
    mode: Mode
    for: string
    yes: string[]
    no: string[]
    help?: string
    /** What Cefiro does with the card at boot. */
    does: string
  }
  const modes = $derived<Option[]>([
    {
      mode: 'sriov',
      for: t('Varias máquinas a la vez, o una sin monitores', 'Several machines at once, or one without monitors'),
      yes: [t('Cada VM recibe su parte de memoria y de GPU', 'Each VM gets its share of memory and GPU'), t('El host la sigue midiendo y actualizando', 'The host keeps measuring and updating it')],
      no: [t('Los monitores conectados a la tarjeta solo los usa el host', 'Monitors plugged into the card only work for the host')],
      does: t('Se queda en el host con su driver, xe', 'It stays on the host with its driver, xe'),
    },
    {
      mode: 'vfio',
      for: t('Una máquina de juegos o de escritorio, con sus monitores', 'A gaming or desktop machine, with its monitors'),
      yes: [t('La VM la usa como si estuviera instalada en ella', 'The VM uses it as if it were installed inside'), t('Funcionan sus salidas de vídeo y audio', 'Its video and audio outputs work')],
      no: [t('El host se queda sin ella: ni medidas ni firmware', 'The host goes without it: no readings, no firmware'), t('Solo una VM a la vez', 'Only one VM at a time')],
      does: t('Queda apartada para la VM desde el encendido, con vfio-pci', 'It is set apart for the VM from power-on, with vfio-pci'),
    },
    {
      mode: 'xe',
      for: t('El propio host y sus contenedores: vídeo, IA, escritorio', 'The host itself and its containers: video, AI, desktop'),
      yes: [t('Los contenedores la comparten sin repartirla', 'Containers share it without splitting it'), t('Se puede medir y actualizar el firmware', 'It can be measured and its firmware updated')],
      no: [t('Las VM no la ven', 'VMs cannot see it')],
      help: t('Así arranca una tarjeta recién puesta.', 'This is how a newly installed card starts.'),
      does: t('Arranca con su driver, xe, sin particiones', 'It starts with its driver, xe, and no partitions'),
    },
    {
      mode: 'none',
      for: t('Saber si un fallo viene de la tarjeta, sin sacarla del equipo', 'Finding out whether a fault comes from the card, without taking it out'),
      yes: [t('Ningún driver la toca al arrancar', 'No driver touches it at boot')],
      no: [t('No la puede usar nadie', 'Nobody can use it')],
      does: t('Ninguno toma la tarjeta', 'None takes the card'),
    },
  ])
  const now = $derived(modes.find((m) => m.mode === mode))
  /** The VMs that would take the whole card from the host while it runs. */
  const takers = $derived(card && card.now !== 'vfio' && card.next !== 'vfio' ? (g?.users ?? []).filter((u) => u.kind === 'vm') : [])
  /** The split of every boot: the saved one or, while there is none, the one there is now. */
  const saved = $derived.by(() => {
    const now = g?.vfs ?? []
    const wanted = g?.sriov.desired?.vfs ?? []
    const name = (label: string, i: number) => label || (now[i]?.users[0] ? userName(now[i].users[0]) : t(`Partición ${i + 1}`, `Partition ${i + 1}`))
    return wanted.length ? wanted.map((v, i) => ({ name: name(v.label, i), bytes: v.vramMib * 2 ** 20 })) : now.map((v, i) => ({ name: name(v.label, i), bytes: v.vram }))
  })

  let params = $state<Record<string, boolean>>({})
  let byHand = $state(false)
  $effect(() => {
    void app.applied('boot.params')
    params = {}
  })
  /** The filled button is the one of what has been chosen last. */
  const onlyOptions = $derived(byHand && Object.keys(params).length > 0 && (!card || mode === card.next))
  const advice = $derived({
    recommended: { tone: 'good', text: t('Recomendado', 'Recommended') },
    optional: { tone: 'plain', text: t('Opcional', 'Optional') },
    avoid: { tone: 'bad', text: t('Mejor evitarlo', 'Better avoided') },
    useless: { tone: 'plain', text: t('No hace nada', 'Does nothing') },
  } as const)
  /** Set by hand or by another guide, and not part of what the profile brings. */
  const extra = $derived((boot?.params ?? []).filter((p) => p.configured && !options.some((o) => o.param === p.param)))
  const leftover = $derived(extra.filter((p) => p.advice === 'useless' || p.advice === 'avoid'))
</script>

<Page
  icon="boot"
  title={t('Arranque', 'Boot')}
  help={t('Elige para qué es la tarjeta y Cefiro deja listo lo que hace falta: el driver, las particiones y las opciones del kernel. Nada cambia hasta que reinicies, y siempre puedes volver atrás.', 'Choose what the card is for and Cefiro gets everything ready: the driver, the partitions and the kernel options. Nothing changes until you reboot, and you can always go back.')}
>
  {#if boot && !boot.supported}<Notice level="warn" title={t('No sé cambiar el arranque de este sistema', 'I cannot change how this system boots')}><p>{tx(boot.reason)}</p></Notice>{/if}
  {#if card?.now === 'sriov' && card.next === 'xe'}
    <Notice level="warn" title={t('El reparto actual se perderá al reiniciar', 'The current split will be lost at the next reboot')} help={t('Las particiones viven solo hasta que se apaga el equipo.', 'Partitions only last until the machine turns off.')}>
      <p>{t('Para tenerlo en cada arranque, elige «Repartida para varias VM»', 'To have it at every boot, choose “Split for several VMs”')}</p>
    </Notice>
  {:else if card?.now === 'xe' && card.next === 'sriov' && !g?.sriov.desired?.vfs.length && !card.conflicts?.some((c) => c.splits)}
    <Notice level="info" title={t('Falta decidir cómo repartirla', 'How to split it is still undecided')}>
      <p>{t('Hasta que guardes un reparto, arranca entera.', 'Until you save a split, it starts whole.')} <a href="#/partitions">{t('Hacer el reparto', 'Split it')}</a></p>
    </Notice>
  {:else if g && card?.now === 'xe' && card.next === 'sriov' && misfit(g)}
    <Notice level="warn" title={misfit(g)}>
      <p>{t('Así no se puede crear al arrancar.', 'It cannot be created at boot like this.')} <a href="#/partitions">{t('Hacer otro reparto', 'Make another split')}</a></p>
    </Notice>
  {:else if g && service?.failed && card?.now === 'xe' && card.next === 'sriov' && g.sriov.desired?.vfs.length && !g.sriov.staged}
    <Notice level="warn" title={t('En el último arranque no se pudieron crear las particiones', 'The partitions could not be created at the last boot')}>
      {#if app.state?.host.iommu === false && g.sriov.desired.vfs.some((v) => v.driver !== 'xe')}
        <p>{t('La IOMMU está apagada, y sin ella no se puede dar una partición a una VM. Reinicia y actívala en la BIOS.', 'The IOMMU is off, and without it no partition can be given to a VM. Reboot and turn it on in the BIOS.')}</p>
      {:else if later(g)}
        <p>{t(`La configuración que has escrito después en la tarjeta admite ${g.nextVfs}. Reinicia y se crearán.`, `The configuration you have written to the card since takes ${g.nextVfs}. Reboot and they will be created.`)}</p>
      {:else if boot?.params?.some((p) => p.active !== p.configured)}
        <p>{t('Desde entonces ha cambiado una opción del kernel. Reinicia para probarla.', 'A kernel option has changed since then. Reboot to try it.')}</p>
      {:else}
        <p>{t('Otro reinicio no lo arregla.', 'Another reboot does not fix it.')} <a href="#/partitions">{t('Aplicar el reparto en Particiones', 'Apply the split on Partitions')}</a>: {t('ahí verás qué lo impide.', 'there you will see what prevents it.')}</p>
      {/if}
    </Notice>
  {:else if card && card.now !== card.next}
    <Notice level="warn" title={t('Hay un cambio esperando al reinicio', 'A change is waiting for the reboot')}>
      <p>{t('Ahora:', 'Now:')} {modeName(card.now)}. {t('Tras reiniciar:', 'After the reboot:')} {modeName(card.next)}.</p>
    </Notice>
  {:else if g?.sriov.staged}
    <Notice level="info" title={t('El reparto nuevo se creará al reiniciar', 'The new split will be created at the next reboot')}>
      <p>{t(`Hasta entonces sigue el de ahora, que tiene ${g.vfs.length}. El nuevo tendrá ${g.sriov.desired?.vfs.length}.`, `Until then the current one stays, with ${g.vfs.length}. The new one will have ${g.sriov.desired?.vfs.length}.`)}</p>
    </Notice>
  {/if}
  {#if takers.length}
    {const who = $derived(takers.map(userName).join(', '))}
    <Notice level="warn" title={t(`La tarjeta entera está asignada a ${who}`, `The whole card is assigned to ${who}`)}>
      <p>{card?.now === 'sriov' ? t('Si arranca así, el host pierde la tarjeta y desaparecen las particiones.', 'If it starts like that, the host loses the card and the partitions disappear.') : t('Si arranca así, le quita la tarjeta al host en marcha, y a algunos se les ha colgado el equipo en ese momento.', 'If it starts like that, it takes the card from the host while it runs, and some people had the machine hang at that moment.')} {t('Si la quieres para esa VM, elige «Entera para una VM». Si no, quítasela en su configuración.', 'If you want it for that VM, choose “Whole for one VM”. If not, remove it in its configuration.')}</p>
    </Notice>
  {/if}
  {#each card?.conflicts ?? [] as c}
    <Notice level={c.harmless ? 'info' : 'warn'} ><p>{tx(c.explain)}</p><p class="small"><code>{c.file}</code>: <code>{c.line}</code></p></Notice>
  {/each}
  {#if boot?.stale?.length}
    <Notice level="warn" title={t('Quedan reservas de una tarjeta que ya no está donde estaba', 'Some reservations are left from a card that is no longer where it was')}>
      <ul class="stale">{#each boot.stale as s (s.bdf)}<li><code>{s.bdf}</code> {modeName(s.mode)} <span class="small muted mono">{s.ids}</span></li>{/each}</ul>
      <p>{t('Si aparece ahí una tarjeta igual, el host la apartará al arrancar. Si la tuya va a volver al mismo sitio, déjalas.', 'If an identical card turns up there, the host will set it aside at boot. If yours is going back to the same place, leave them.')}</p>
      <div><button class="btn small" disabled={app.planning || !boot.supported} onclick={() => app.propose({ kind: 'boot.cleanup' })}>{t('Quitar las reservas antiguas', 'Remove the old reservations')}</button></div>
    </Notice>
  {/if}

  {#if g && card}
    <div class="choices" role="radiogroup" aria-label={t('Para qué es la tarjeta', 'What the card is for')}>
      {#each modes as o (o.mode)}
        {const p = $derived(card.profiles.find((x) => x.mode === o.mode))}
        <Choice group="mode" value={o.mode} title={modeName(o.mode)} lead={o.for} help={o.help} yes={o.yes} no={o.no} on={mode === o.mode} off={p?.blocked} disabled={p?.blocked && card.next !== o.mode} onpick={() => (picked = o.mode)}>
          {#snippet pills()}
            {#if card.now === o.mode}<Pill tone="accent">{t('Ahora', 'Now')}</Pill>{/if}
            {#if card.next === o.mode && card.now !== card.next}<Pill tone="warn">{t('Tras reiniciar', 'After a reboot')}</Pill>{/if}
            {#if p?.blocked && boot?.supported}<Pill>{t('Todavía no se puede', 'Not possible yet')}</Pill>{/if}
          {/snippet}
          {#if p && tx(p.why)}
            <span class={['why small', p.blocked && 'stop']}>{tx(p.why)} {tx(p.fix)}{#if p.page === 'firmware'}{' '}<a href="#/firmware">{t('Ir a Firmware', 'Go to Firmware')}</a>{/if}</span>
          {/if}
        </Choice>
      {/each}
    </div>

    <section class="panel stack does">
      <div class="helped">
        <h2>{t('Lo que hará al arrancar', 'What it will do at boot')}</h2>
        <Help about={t('Lo que hará al arrancar', 'What it will do at boot')} text={t('Todo va en el mismo plan y con el mismo reinicio. Puedes quitar o poner lo que quieras.', 'Everything goes in the same plan, with the same reboot. You can add or remove whatever you like.')} />
      </div>
      <ul class="rows">
        <li>
          <span class="what"><Icon name="boot" />{t('Driver', 'Driver')}</span>
          <span>{now?.does}</span>
        </li>
        {#if mode === 'sriov'}
          <li>
            <span class="what"><Icon name="partitions" />{t('Particiones', 'Partitions')} <Help about={t('Particiones', 'Partitions')} text={t('Un servicio del host las crea en cada arranque, antes de que se enciendan las VM. El reparto se puede cambiar después en Particiones.', 'A service on the host creates them at every boot, before the VMs start. The split can be changed later on Partitions.')} /></span>
            <div class="stack tight">
              {#if choosing}
                <p>{t('Falta decidir el reparto. Elige uno:', 'How to split it is still undecided. Choose one:')}</p>
                {#if presets.value}<Splits presets={presets.value} total={g.sriov.usableVram / 2 ** 20} picked={split} onpick={(p) => (split = p.id)} first={['expected', 'desktop-service', 'large-small', 'equal-2', 'equal-3']} />{/if}
              {:else if profile?.needsSplit}<p>{t('Falta decidir el reparto. Podrás hacerlo en Particiones después de reiniciar.', 'How to split it is still undecided. You will be able to do it on Partitions after the reboot.')}</p>
              {:else}
                <p class="parts">{#each saved as v, i}<span><i style:background={vfColor(i + 1)}></i>{v.name}{#if v.bytes > 0}{' '}<span class="muted num">{gb(v.bytes)}</span>{/if}</span>{/each}</p>
                <p class="small"><a href="#/partitions">{t('Cambiar el reparto', 'Change the split')}</a></p>
              {/if}
            </div>
          </li>
        {/if}
        {#if mode === 'xe' && g.renderPath}
          <li>
            <span class="what"><Icon name="target" />{t('Para un contenedor', 'For a container')} <Help about={t('Para un contenedor', 'For a container')} text={t(`Esta ruta no cambia al reiniciar, y ${g.render.split('/').pop()} sí puede cambiar.`, `This path does not change after a reboot, and ${g.render.split('/').pop()} may.`)} /></span>
            <div class="stack tight">
              <p>{t('Dale esta ruta:', 'Give it this path:')}</p>
              <Copy text={g.renderPath} />
            </div>
          </li>
        {/if}
        {#if options.length}
          <li>
            <span class="what"><Icon name="tuning" />{t('Opciones del kernel', 'Kernel options')}</span>
            <div class="stack">
              {#if options.some((o) => o.param === 'pci=noats' && !o.set && !o.on)}
                <fieldset>
                  <legend>{t('¿Se ha colgado el equipo alguna vez al encender o apagar una VM con la tarjeta?', 'Has the machine ever hung when starting or stopping a VM with the card?')}</legend>
                  <div class="segmented">
                    <button type="button" aria-pressed={hung === true} onclick={() => { hung = true; delete own['pci=noats'] }}>{t('Sí', 'Yes')}</button>
                    <button type="button" aria-pressed={hung === false} onclick={() => { hung = false; delete own['pci=noats'] }}>{t('No, o no lo sé', 'No, or I do not know')}</button>
                  </div>
                </fieldset>
              {/if}
              {#each options as o (o.param)}
                <label class="option">
                  <input type="checkbox" checked={o.wanted} disabled={blocked} onchange={(e) => (own[o.param] = e.currentTarget.checked)} />
                  <span><span class="row"><code>{o.param}</code>{#if o.set}<Pill>{t('Puesta', 'Set')}</Pill>{/if}</span><span class="small muted">{tx(o.why)}</span></span>
                </label>
              {/each}
            </div>
          </li>
        {/if}
      </ul>
      <div class="row foot">
        <button class={['btn', !onlyOptions && 'primary']} disabled={app.planning || !toApply} onclick={() => app.propose({ kind: 'boot.mode', gpu: g.bdf, mode, ...(Object.keys(edits).length && { params: $state.snapshot(edits) }), ...(choosing && { preset: split }) })}>{t('Revisar y aplicar', 'Review and apply')}</button>
        {#if choosing && !split}<span class="muted small">{t('Falta elegir el reparto', 'The split is still to be chosen')}</span>
        {:else if !toApply && !blocked}<span class="muted small">{t('Ya está así', 'It is already like this')}</span>{/if}
      </div>
    </section>
    {#if leftover.length && !byHand}
      <p class="small muted">{leftover.length === 1 ? t('Queda una opción de otra guía que sobra o hace daño', 'One option from another guide is left that is useless or harmful') : t(`Quedan ${leftover.length} opciones de otras guías que sobran o hacen daño`, `${leftover.length} options from other guides are left that are useless or harmful`)}: {#each leftover as p, i}{i ? ', ' : ''}<code>{p.param}</code>{/each}. <button class="link" onclick={() => (byHand = true)}>{t('Verlas', 'See them')}</button></p>
    {/if}
  {/if}

  {#if service || boot?.params?.length}
    <details class="hand" bind:open={byHand}>
      <summary><h2>{t('Ajustarlo a mano', 'Adjust it by hand')}</h2><span class="muted small">{t('El servicio de arranque y las opciones del kernel', 'The boot service and the kernel options')}</span></summary>
      <div class="cols">
  {#if service}
    <section class="panel stack">
      <div class="row between">
        <div class="helped">
          <h2>{t('Servicio de arranque', 'Boot service')}</h2>
          <Help about={t('Servicio de arranque', 'Boot service')} text={t('Crea las particiones y aplica los límites al encender, antes de que se inicien las máquinas virtuales. Vive en el host, así que no depende de que este contenedor arranque a tiempo. Se instala solo cuando un modo o un límite guardado lo necesita; aquí puedes ponerlo o quitarlo a mano.', 'Creates the partitions and applies the limits at power-on, before the virtual machines start. It lives on the host, so it does not depend on this container starting in time. It is installed by itself when a mode or a saved limit needs it; here you can add or remove it by hand.')} />
        </div>
        {#if service.failed}<Pill tone="bad">{t('Falló en el último arranque', 'Failed at the last boot')}</Pill>
        {:else if service.installed && service.enabled}<Pill>{t('Activo', 'Active')}</Pill>
        {:else}<Pill>{t('Sin instalar', 'Not installed')}</Pill>{/if}
      </div>
      {#if service.legacy}<Notice level="warn" title={t(`Ya hay otro servicio que hace lo mismo: ${service.legacy}`, `Another service already does the same: ${service.legacy}`)}><p>{t('Los dos se pisarían. Al instalar este se ofrece desactivar el otro.', 'The two would fight. Installing this one offers to disable the other.')}</p></Notice>{/if}
      <div class="row foot">
        {#if !service.installed || service.outdated}<button class="btn" disabled={app.planning} onclick={() => app.propose({ kind: 'boot.service', install: true })}>{service.outdated ? t('Actualizar', 'Update') : t('Instalar', 'Install')}</button>{/if}
        {#if service.installed}<button class="btn quiet" disabled={app.planning} onclick={() => app.propose({ kind: 'boot.service', install: false })}>{t('Desinstalar', 'Uninstall')}</button>{/if}
      </div>
    </section>
  {/if}

  {#if boot?.params?.length}
    <section class="panel stack">
      <h2>{t('Opciones del kernel', 'Kernel options')}</h2>
      <ul class="params rows">
        {#each boot.params as p (p.param)}
          {const on = $derived(params[p.param] ?? p.configured)}
          {const addable = $derived(p.configured || p.advice === 'recommended' || p.advice === 'optional' || p.param.startsWith('pcie_acs_override'))}
          <!-- What may do harm, or is about to be changed, is explained in sight. -->
          {const told = $derived(p.advice === 'avoid' || on !== p.configured)}
          <li>
            <label>
              <input type="checkbox" checked={on} disabled={!boot.supported || !addable} onchange={(e) => { const v = e.currentTarget.checked; if (v === p.configured) delete params[p.param]; else params[p.param] = v }} />
              <span>
                <span class="row"><code>{p.param}</code> <strong>{tx(p.title)}</strong> {#if p.configured && (p.advice === 'recommended' || p.advice === 'optional')}<Pill>{t('Puesta', 'Set')}</Pill>{:else}<Pill tone={advice[p.advice].tone}>{advice[p.advice].text}</Pill>{/if}
                  {#if p.active !== p.configured}<Pill tone="warn">{p.configured ? t('Activa tras reiniciar', 'Active after a reboot') : t('Se irá al reiniciar', 'Gone after a reboot')}</Pill>{/if}</span>
                {#if told}<span class="small muted">{tx(p.body)}</span>{/if}
              </span>
            </label>
            {#if !told}<Help about={p.param} text={tx(p.body)} />{/if}
          </li>
        {/each}
      </ul>
      {#if Object.keys(params).length}<div class="foot"><button class={['btn', onlyOptions && 'primary']} disabled={app.planning} onclick={() => app.propose({ kind: 'boot.params', params: $state.snapshot(params) })}>{t('Revisar y aplicar las opciones', 'Review and apply the options')}</button></div>{/if}
    </section>
  {/if}
      </div>
    </details>
  {/if}
</Page>

<style>
  .stale {
    display: grid;
    gap: 4px;
  }
  .why {
    margin-top: 4px;
    color: var(--warning-ink);
  }
  .why.stop {
    color: var(--ink-2);
  }
  .parts {
    display: flex;
    flex-wrap: wrap;
    gap: 6px 20px;
  }
  .parts > span {
    display: inline-flex;
    align-items: center;
    gap: 8px;
  }
  .parts i {
    width: 10px;
    height: 10px;
    border-radius: 3px;
    forced-color-adjust: none;
  }
  fieldset {
    display: grid;
    gap: 8px;
    justify-items: start;
    margin: 0;
    padding: 0;
    border: 0;
  }
  legend {
    margin-bottom: 8px;
    padding: 0;
  }
  .option,
  .params label {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 12px;
    cursor: pointer;
  }
  .option > span,
  .params label > span {
    display: grid;
    gap: 4px;
  }
  .params li {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 12px;
  }
  .hand > summary {
    flex-wrap: wrap;
    gap: 4px 12px;
    padding: 8px 0;
  }
  .cols {
    display: grid;
    grid-template-columns: minmax(0, 2fr) minmax(0, 3fr);
    align-items: start;
    gap: 16px;
    margin-top: 8px;
  }
  @container page (max-width: 1100px) {
    .cols {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
