<script lang="ts">
  import { app, resource } from '../lib/app.svelte'
  import { follow } from '../lib/form.svelte'
  import { gb, listed, mib, num } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { Preset, SRIOVConfig, User, VFConfig } from '../lib/types'
  import { later, misfit, shares, userName, vfColor, vfTitle, type Segment } from '../lib/vf'
  import Help from '../ui/Help.svelte'
  import Icon from '../ui/Icon.svelte'
  import Notice from '../ui/Notice.svelte'
  import Page from '../ui/Page.svelte'
  import Splits from '../ui/Splits.svelte'
  import Strip from '../ui/Strip.svelte'

  const g = $derived(app.gpu)
  const bdf = $derived(app.gpu?.bdf)
  const presets = resource<Preset[]>(() => (bdf ? `gpus/${bdf}/presets` : null))
  /** The machines there are, so that nobody has to type a name. */
  const machines = resource<Pick<User, 'kind' | 'name'>[]>(() => (bdf ? 'guests' : null))
  const names = $derived((machines.value ?? []).map((m) => m.name).filter((n) => n && !draft.vfs.some((v) => v.label === n)))
  const usable = $derived(g ? Math.floor(g.sriov.usableVram / 2 ** 20) : 0)
  /** The driver needs this much for itself. */
  const reserve = 128
  const grain = 256

  // The hardware has no priorities: a longer turn is one. So a priority is how
  // long a turn is next to the usual one of this split.
  const levels = [
    { x: 0.25, name: () => t('Mínima', 'Lowest') },
    { x: 0.5, name: () => t('Baja', 'Low') },
    { x: 1, name: () => t('Normal', 'Normal') },
    { x: 2, name: () => t('Alta', 'High') },
    { x: 4, name: () => t('Máxima', 'Highest') },
  ]
  const paces = [
    { ms: 4, name: () => t('Cortos (4 ms)', 'Short (4 ms)'), why: () => t('Más fluido con muchas máquinas', 'Smoother with many machines') },
    { ms: 8, name: () => t('Medios (8 ms)', 'Medium (8 ms)') },
    { ms: 16, name: () => t('Largos (16 ms)', 'Long (16 ms)'), why: () => t('Rinde algo más en cálculo', 'Computes a little faster') },
    { ms: 32, name: () => t('Muy largos (32 ms)', 'Very long (32 ms)') },
  ]
  /**
   * The normal turn of a split whose own is not known: the one that makes most of its turns a
   * priority with a name. A partition with a long turn is one with a high priority, and must not
   * become the normal of the rest.
   */
  function normal(c: SRIOVConfig): number {
    const all = [...c.vfs.map((v) => v.quantumMs), c.hostQuantumMs].filter((q) => q > 0)
    const known = paces.map((p) => p.ms)
    const could = [...new Set([...known, ...all.flatMap((q) => levels.map((l) => q / l.x))])].filter(Number.isInteger)
    const fit = (p: number) => [all.filter((q) => levels.some((l) => p * l.x === q)).length, all.filter((q) => q === p).length, known.includes(p) ? 1 : 0, -Math.abs(Math.log2(p / 16))]
    return could.toSorted((a, b) => fit(b).map((x, i) => x - (fit(a)[i] ?? 0)).find((x) => x) ?? 0)[0] ?? 16
  }
  const turns = $derived(levels.map((l) => ({ ms: pace * l.x, name: l.name })).filter((l) => Number.isInteger(l.ms)))
  function priority(ms: number): string {
    if (!g?.sriov.canSched) return t('La del driver', "The driver's")
    if (!ms) return t('Sin límite de turno', 'No turn limit')
    return `${ms < pace ? t('Baja', 'Low') : t('Alta', 'High')} (${num(ms)} ms)`
  }
  function setPace(ms: number) {
    const f = ms / pace
    for (const v of draft.vfs) if (v.quantumMs) v.quantumMs = Math.max(1, Math.round(v.quantumMs * f))
    if (draft.hostQuantumMs) draft.hostQuantumMs = Math.max(1, Math.round(draft.hostQuantumMs * f))
    draft.paceMs = ms
  }
  const normalized = (c: SRIOVConfig): SRIOVConfig => ({ ...c, paceMs: c.paceMs || normal(c) })
  function start(c: SRIOVConfig, p?: Preset) {
    draft = normalized(c)
    preset = p
  }

  let draft = $state<SRIOVConfig>({ vfs: [], hostQuantumMs: 16, hostTimeoutUs: 16000, paceMs: 16 })
  /** What a normal turn lasts in this split. It is saved with it: the turns alone do not tell. */
  const pace = $derived(draft.paceMs || 16)
  let advanced = $state(false)
  let preset = $state<Preset>()
  const picked = $derived(preset && JSON.stringify(draft) === JSON.stringify(normalized(preset.config)) ? preset.id : '')

  const turnsOf = (c: SRIOVConfig) => [...c.vfs.map((v) => v.quantumMs), c.hostQuantumMs].join()
  function live(): SRIOVConfig {
    const saved = g?.sriov.desired
    if (!g?.vfs.length) {
      const c = structuredClone(saved ?? { vfs: [], hostQuantumMs: 16, hostTimeoutUs: 16000 })
      return { ...c, paceMs: c.paceMs || normal(c) }
    }
    const c: SRIOVConfig = {
      vfs: g.vfs.map((v) => ({
        vramMib: v.vram >= 0 ? Math.round(v.vram / 2 ** 20) : (saved?.vfs[v.n - 1]?.vramMib ?? 0),
        quantumMs: v.quantumMs,
        timeoutUs: v.timeoutUs,
        driver: v.driver === 'xe' ? 'xe' : v.driver ? 'vfio-pci' : 'none',
        label: v.label,
      })),
      hostQuantumMs: g.sriov.pfQuantumMs,
      hostTimeoutUs: g.sriov.pfTimeoutUs,
    }
    return { ...c, paceMs: (saved && turnsOf(saved) === turnsOf(c) && saved.paceMs) || normal(c) }
  }
  const discard = follow({
    topic: () => `${bdf} ${app.applied('sriov.apply', bdf)} ${app.applied('sriov.disable', bdf)}`,
    live,
    form: () => draft,
    start,
  })

  const used = $derived(draft.vfs.reduce((a, v) => a + v.vramMib, 0))
  const free = $derived(usable - used)
  const quanta = $derived([...draft.vfs.map((v) => v.quantumMs), draft.hostQuantumMs])
  // A zero turn or cutoff lets a function hold the GPU without a time limit.
  const unbounded = $derived(quanta.includes(0) || draft.hostTimeoutUs === 0 || draft.vfs.some((v) => v.timeoutUs === 0))
  const share = $derived(shares(quanta))
  const window = $derived(g && draft.vfs.length ? (g.sriov.barFor[draft.vfs.length - 1] ?? 0) / 2 ** 20 : 0)
  // Nothing to say about a number of partitions that the card does not take.
  const windows = $derived.by(() => {
    const n = draft.vfs.length || 1
    const each = g?.sriov.barFor[n - 1]
    if (!each) return ''
    return n === 1
      ? t(`Con una sola partición, su ventana es de ${gb(each)}.`, `With a single partition, its window is ${gb(each)}.`)
      : t(`Con ${n} particiones, cada ventana es de ${gb(each)}.`, `With ${n} partitions, each window is ${gb(each)}.`)
  })
  const wait = $derived.by(() => {
    const each = [...draft.vfs.map((v) => v.quantumMs + v.timeoutUs / 1000), draft.hostQuantumMs + draft.hostTimeoutUs / 1000]
    return Math.max(0, each.reduce((a, b) => a + b, 0) - Math.min(...each))
  })
  /** Nothing split yet: the examples are the way in. */
  const blank = $derived(!g?.vfs.length && !g?.sriov.desired?.vfs.length)
  const changed = $derived(JSON.stringify(draft) !== JSON.stringify(live()))
  /** The form is what the card has, turns included: applying it only saves it. */
  const same = $derived(!!g?.vfs.length && !changed && !g.sriov.turnsDiffer && !g.sriov.broken)
  const kept = $derived(same && !g?.sriov.other && !g?.sriov.drift?.length && !g?.sriov.staged && !!g?.sriov.desired && !g.sriov.desired.noted)
  const sizes = (c: SRIOVConfig) => c.vfs.map((v) => v.vramMib).join()
  /** One that is already there has its room, whatever is left: only its memory can change that. */
  const over = $derived(free < reserve && !(g?.vfs.length && !g.sriov.broken && sizes(draft) === sizes(live())))
  const parts = (n = 0) => (n === 1 ? t('1 partición', '1 partition') : t(`${n} particiones`, `${n} partitions`))
  const running = $derived(listed([...new Set((g?.vfs ?? []).flatMap((v) => v.users.filter((u) => u.running).map(userName)))]))

  /** Who has now a partition that would not be there, or that nobody could use. */
  const left = $derived((g?.vfs ?? []).filter((v) => !draft.vfs[v.n - 1] || draft.vfs[v.n - 1]?.driver === 'none').flatMap((v) => v.users))
  const without = $derived.by(() => {
    if (!left.length) return ''
    const who = listed(left.map(userName))
    const one = left.length === 1
    const vms = left.every((u) => u.kind === 'vm')
    if (vms) return one ? t(`Con este reparto, ${who} se queda sin partición y no arrancará`, `With this split, ${who} is left without a partition and will not start`) : t(`Con este reparto, ${who} se quedan sin partición y no arrancarán`, `With this split, ${who} are left without a partition and will not start`)
    return one ? t(`Con este reparto, ${who} se queda sin partición`, `With this split, ${who} is left without a partition`) : t(`Con este reparto, ${who} se quedan sin partición`, `With this split, ${who} are left without a partition`)
  })
  const boot = $derived(app.state?.boot)
  const atBoot = $derived(boot?.cards?.find((c) => c.bdf === bdf))
  const repeated = $derived(atBoot?.next === 'sriov')
  /** The saved split does not fit yet: the button waits for the restart as well. */
  const waits = $derived(!!g && !g.vfs.length && later(g))

  const title = (v: VFConfig, i: number) => v.label || g?.vfs[i]?.users.map(userName)[0] || vfTitle({ n: i + 1, label: '' })
  const memory = $derived<Segment[]>([
    ...draft.vfs.map((v, i) => ({ key: String(i + 1), title: title(v, i), detail: mib(v.vramMib), size: Math.max(v.vramMib, 1), color: vfColor(i + 1) })),
    { key: 'host', title: 'Host', detail: mib(Math.max(free, 0)), size: Math.max(free, usable / 300), color: 'var(--c0)', rest: true },
  ])
  const time = $derived<Segment[]>(
    share.map((s, i) => {
      const v = draft.vfs[i]
      return { key: v ? String(i + 1) : 'host', title: v ? title(v, i) : 'Host', detail: `${num(s * 100)} %`, size: s, color: v ? vfColor(i + 1) : 'var(--c0)', rest: !v }
    }),
  )

  function bounds(i: number) {
    const a = draft.vfs[i]
    const b = draft.vfs[i + 1]
    if (!a) return { min: 0, max: 0, value: 0 }
    const minDelta = -Math.max(0, a.vramMib - Math.min(grain, a.vramMib))
    const maxDelta = b ? Math.max(0, b.vramMib - Math.min(grain, b.vramMib)) : Math.max(0, free - reserve)
    return { min: a.vramMib + minDelta, max: a.vramMib + maxDelta, value: a.vramMib }
  }
  function resize(i: number, delta: number): number {
    const a = draft.vfs[i]
    if (!a) return 0
    const b = draft.vfs[i + 1]
    const range = bounds(i)
    const d = Math.max(range.min, Math.min(a.vramMib + delta, range.max)) - a.vramMib
    a.vramMib += d
    if (b) b.vramMib -= d
    return d
  }
  function count(n: number) {
    if (!g) return
    n = Math.max(0, Math.min(n, g.totalVfs)) // a saved split may have more than the card takes now
    while (draft.vfs.length > n) draft.vfs.pop()
    while (draft.vfs.length < n) {
      const room = usable - reserve - draft.vfs.reduce((a, v) => a + v.vramMib, 0)
      const size = Math.floor(room / (n - draft.vfs.length) / grain) * grain
      draft.vfs.push({ vramMib: Math.max(size, 0), quantumMs: pace, timeoutUs: draft.vfs[0]?.timeoutUs ?? 16000, driver: 'vfio-pci', label: '' })
    }
  }
  type Typing = { currentTarget: HTMLInputElement }
  /** An empty box is somebody about to type, not a number: the last one stands, and comes
   * back if nothing is typed. */
  function recount({ currentTarget: box }: Typing) {
    if (!Number.isNaN(box.valueAsNumber)) count(Math.trunc(box.valueAsNumber))
    box.value = String(draft.vfs.length)
  }
  function typed(v: VFConfig, { currentTarget: box }: Typing) {
    if (box.valueAsNumber >= 0) v.vramMib = Math.trunc(box.valueAsNumber)
  }
  function even() {
    const size = Math.max(0, Math.floor((usable - Math.max(reserve, 512)) / draft.vfs.length / grain) * grain)
    for (const v of draft.vfs) v.vramMib = size
  }
  const timeouts = [
    { us: 16000, name: () => t('Corta (16 ms)', 'Short (16 ms)'), why: () => t('Si una se cuelga, las demás casi no lo notan', 'If one hangs, the others hardly notice') },
    { us: 1000000, name: () => t('Media (1 s)', 'Medium (1 s)') },
    { us: 10000000, name: () => t('Larga (10 s)', 'Long (10 s)'), why: () => t('Para cálculos largos, pero una colgada frena al resto', 'For long computations, but one that hangs stalls the rest') },
  ]
  function timeout(us: number) {
    draft.hostTimeoutUs = us
    for (const v of draft.vfs) v.timeoutUs = us
  }
  const commonTimeout = $derived(draft.vfs.every((v) => v.timeoutUs === draft.hostTimeoutUs) ? draft.hostTimeoutUs : -1)
</script>

{#snippet why(id: string, text?: () => string)}{#if text}<p class="small muted" {id}>{text()}</p>{/if}{/snippet}

<Page
  icon="partitions"
  title={t('Particiones', 'Partitions')}
  help={t('Reparte la tarjeta entre varias máquinas virtuales. Cada partición tiene su propia memoria y se turna con las demás para usar la GPU. Los ejemplos son un punto de partida: luego puedes cambiar lo que quieras.', 'Split the card among several virtual machines. Each partition has its own memory and takes turns with the others to use the GPU. The examples are a starting point: you can change anything afterwards.')}
>
  {#if g && !g.sriov.supported}
    <Notice level="warn" title={t('Ahora no se puede repartir', 'It cannot be split right now')}><p>{tx(g.sriov.reason)}</p></Notice>
  {:else if g}
    {#if misfit(g)}
      <Notice level="warn" title={misfit(g)} help={t('Mientras no lo cambies se conserva, por si la tarjeta vuelve a admitir más, por ejemplo con otro firmware.', 'Until you change it, it is kept in case the card takes more again, for example with other firmware.')}>
        <p>{t('Así no se puede aplicar. Prepara otro en esta página o quita el guardado.', 'It cannot be applied like this. Prepare another one on this page, or remove the saved one.')}</p>
      </Notice>
    {:else if waits}
      <Notice level="info" title={repeated && app.state?.host.iommu !== false ? t('Este reparto se creará al reiniciar', 'This split will be created at the next reboot') : t('Este reparto cabe después de reiniciar', 'This split fits after the reboot')}>
        <p>{t(`Ahora la tarjeta admite ${parts(g.totalVfs)}. Con la configuración que has escrito admite ${g.nextVfs}, desde el próximo arranque. Hasta entonces no se puede aplicar.`, `The card now takes ${parts(g.totalVfs)}. With the configuration you have written it takes ${g.nextVfs}, from the next boot on. Until then it cannot be applied.`)}</p>
      </Notice>
    {:else if g.sriov.drift?.length}
      <Notice level="warn" title={t('El reparto actual no es el que guardaste', 'The current split is not the one you saved')}>
        <ul>{#each g.sriov.drift as d}<li>{tx(d)}</li>{/each}</ul>
      </Notice>
    {:else if g.sriov.staged}
      {const n = $derived(parts(g.sriov.desired?.vfs.length))}
      <Notice level="info" title={g.vfs.length ? t(`Al reiniciar habrá otro reparto, de ${n}`, `After the reboot there will be another split, into ${n}`) : t('Este reparto se creará al reiniciar', 'This split will be created at the next reboot')} help={g.vfs.length ? '' : t('Si no quieres esperar, aplícalo desde esta página y se crea en el momento.', 'If you would rather not wait, apply it from this page and it is created right away.')}>
        {#if g.vfs.length}<p>{t('Abajo ves el de ahora. Si aplicas uno desde esta página, se crea en el momento y sustituye al otro.', 'Below is the current one. If you apply one from this page, it is created right away and replaces the other.')}</p>{/if}
      </Notice>
    {/if}
    {#if g.sriov.broken}
      <Notice level="warn" title={t('Las particiones se crearon a medias y no funcionan', 'The partitions were only half created and do not work')}>
        <p>{t('Al aplicar, Cefiro las quita todas y las crea de nuevo con lo que pongas en esta página.', 'When you apply, Cefiro removes them all and creates them again with what you set on this page.')}</p>
      </Notice>
    {/if}
    {#if g.sriov.turnsDiffer}
      <Notice level="warn" title={t('Las dos unidades de la tarjeta tienen turnos distintos', 'The two units of the card have different turns')} help={t('Una hace los gráficos y el cálculo, y la otra el vídeo. Suele ser cosa de un script que solo cambia una.', 'One does graphics and compute, the other does video. It is usually a script that changes only one.')}>
        <p>{t('Aquí ves los de la de gráficos o, si no se han podido leer, los normales de Cefiro. Al aplicar, las dos se quedan con los que pongas en esta página.', 'Shown here are those of the graphics unit or, if they could not be read, the normal ones of Cefiro. When you apply, both get the ones set on this page.')}</p>
      </Notice>
    {/if}

    {#if atBoot && !repeated && !misfit(g) && !g.sriov.broken && (g.vfs.length || g.sriov.desired?.vfs.length)}
      {#if g.sriov.other}
        {const n = $derived(parts(g.sriov.desired?.vfs.length))}
        <Notice title={t('El reparto dura hasta que se apague el equipo', 'The split lasts until the machine turns off')}>
          <p>{t(`Tienes guardado otro, de ${n}. Si eliges «Repartida para varias VM» en la página Arranque, al arrancar se crea ese y no el de ahora. Para conservar el de ahora, guárdalo antes con el botón del final de esta página, sin cambiar nada.`, `You have another one saved, with ${n}. If you choose “Split for several VMs” on the Boot page, that one is created at boot and not the current one. To keep the current one, save it first with the button at the end of this page, without changing anything.`)}</p>
        </Notice>
      {:else}
        <Notice>
          <div class="row between persist">
            <strong>{t('El reparto dura hasta que se apague el equipo', 'The split lasts until the machine turns off')}</strong>
            <div class="row">
              {#if changed}<span class="small muted">{t('Aplica o descarta antes los cambios', 'Apply or discard changes first')}</span>{/if}
              <button class="btn small" disabled={app.planning || !boot?.supported || changed} onclick={() => app.propose({ kind: 'boot.mode', gpu: g.bdf, mode: 'sriov' })}>{t('Repetirlo en cada arranque', 'Repeat it at every boot')}</button>
            </div>
          </div>
        </Notice>
      {/if}
    {/if}

    <section class="panel stack split">
      <div class="row between">
        <div class="row">
          <h2 id="count">{t('Particiones', 'Partitions')}</h2>
          <span class="stepper">
            <button class="btn small" onclick={() => count(draft.vfs.length - 1)} disabled={!draft.vfs.length} aria-label={t('Quitar una', 'Remove one')}><Icon name="minus" /></button>
            <input class="field num count" type="number" min="0" max={g.totalVfs} value={draft.vfs.length} aria-labelledby="count" onchange={recount} />
            <button class="btn small" onclick={() => count(draft.vfs.length + 1)} disabled={draft.vfs.length >= g.totalVfs} aria-label={t('Añadir una', 'Add one')}><Icon name="plus" /></button>
          </span>
          <span class="muted small">{t(`máx. ${g.totalVfs}`, `max. ${g.totalVfs}`)}</span>
        </div>
        {#if draft.vfs.length > 1 && g.sriov.canVram && usable > reserve}<button class="btn small" onclick={even}>{t('Igualar la memoria', 'Even out the memory')}</button>{/if}
      </div>

      {#if presets.value?.length}
        {#snippet examples()}
          <Splits presets={presets.value ?? []} total={usable} {picked} onpick={(p) => start(structuredClone($state.snapshot(p.config) as SRIOVConfig), p)} />
        {/snippet}
        {#if blank}
          <div class="first">
            <h3>{t('Empieza por un reparto de ejemplo', 'Start from an example split')}</h3>
            {@render examples()}
          </div>
        {:else}
          <details>
            <summary>{t('Repartos de ejemplo', 'Example splits')}</summary>
            <div class="examples">{@render examples()}</div>
          </details>
        {/if}
      {/if}

      {#if draft.vfs.length}
        <div>
          <div class="helped">
            <h3>{t('Memoria', 'Memory')}</h3>
            <Help about={t('Memoria', 'Memory')}>
              <p>{t('Arrastra los bordes para cambiar el tamaño. Un escritorio de oficina va bien con 2 GiB. Un modelo de IA necesita algo más de lo que ocupa su archivo.', 'Drag the edges to resize. An office desktop does well with 2 GiB. An AI model needs somewhat more than the size of its file.')}</p>
              <p>
                {t(
                  `La tarjeta tiene ${gb(g.vramBytes)} de memoria, y eso es lo que se reparte. Además reserva ${gb(g.vfWindow)} de espacio de direcciones en el equipo para las ventanas por las que cada VM mira su memoria.`,
                  `The card has ${gb(g.vramBytes)} of memory, and that is what gets split. It also reserves ${gb(g.vfWindow)} of the machine's address space for the windows through which each VM looks at its memory.`,
                )} {windows}
              </p>
            </Help>
          </div>
          <Strip segments={memory} label={t('Memoria de cada partición', 'Memory of each partition')} step={grain} {bounds} gib={free < 0 ? 0 : usable / 1024} onmove={g.sriov.canVram ? resize : undefined} />
        </div>
        <div>
          <div class="helped">
            <h3>{t('Turno de GPU', 'GPU time')}</h3>
            <Help about={t('Turno de GPU', 'GPU time')} text={t('La parte de cada una cuando todas piden la GPU a la vez. Si una descansa, las otras se quedan su parte. Con más prioridad, el turno es más largo.', 'The share of each one when all want the GPU at once. If one rests, the others take its share. With a higher priority, the turn is longer.')} />
          </div>
          {#if !g.sriov.canSched}
            <p class="muted">{t('El driver gestiona los turnos. No se puede calcular el reparto de tiempo.', 'The driver controls scheduling. Time shares are unknown.')}</p>
          {:else if unbounded}
            <Notice level="warn" title={t('Hay turnos sin límite', 'Some turns have no limit')}>
              <p>{t('Una máquina puede dejar a las demás sin GPU. Revisa las prioridades y la espera máxima en «Ajuste fino de los turnos».', 'One machine can keep the others from using the GPU. Check the priorities and the maximum wait under “Fine-tuning of the turns”.')}</p>
            </Notice>
          {:else}
            <Strip segments={time} label={t('Parte del tiempo de GPU', 'Share of the GPU time')} height={40} />
          {/if}
        </div>

        {#if draft.vfs.some((v) => !v.vramMib)}
          <Notice level="warn" title={t('Hay particiones sin memoria. Reparte la memoria o quita esas particiones.', 'Some partitions have no memory. Redistribute the memory or remove those partitions.')} />
        {/if}
        {#if without}<Notice level="warn" title={without} />{/if}

        <div class="box">
          <datalist id="machines">{#each names as n (n)}<option value={n}></option>{/each}</datalist>
          <table class="vfs">
            <thead>
              <tr>
                <th><span class="visually-hidden">{t('Número', 'Number')}</span></th>
                <th>{t('Nombre', 'Name')}</th>
                <th>{t('Memoria (MiB)', 'Memory (MiB)')}</th>
                <th>{t('Prioridad', 'Priority')}</th>
                <th>{t('Para usarla en', 'To be used in')}</th>
                <th>{t('La usa', 'Used by')}</th>
              </tr>
            </thead>
            <tbody>
              {#each draft.vfs as v, i (i)}
                <tr>
                  <td><span class="dot num" style:--c={vfColor(i + 1)}>{i + 1}</span></td>
                  <td data-label={t('Nombre', 'Name')}><input class="field name" bind:value={v.label} maxlength="40" list="machines" placeholder={title({ ...v, label: '' }, i)} aria-label={t(`Nombre de la partición ${i + 1}`, `Name of partition ${i + 1}`)} /></td>
                  <td data-label={t('Memoria (MiB)', 'Memory (MiB)')}><input class="field num mem" type="number" min="0" max={usable} step={grain} value={v.vramMib} oninput={(e) => typed(v, e)} onblur={(e) => (e.currentTarget.value = String(v.vramMib))} disabled={!g.sriov.canVram} aria-label={t(`Memoria de la partición ${i + 1}`, `Memory of partition ${i + 1}`)} /></td>
                  <td data-label={t('Prioridad', 'Priority')}>
                    <select class="field" bind:value={v.quantumMs} disabled={!g.sriov.canSched} aria-label={t(`Prioridad de la partición ${i + 1}`, `Priority of partition ${i + 1}`)}>
                      {#each turns as p (p.ms)}<option value={p.ms}>{p.name()}</option>{/each}
                      {#if !turns.some((p) => p.ms === v.quantumMs)}<option value={v.quantumMs}>{priority(v.quantumMs)}</option>{/if}
                    </select>
                  </td>
                  <td data-label={t('Para usarla en', 'To be used in')}>
                    <select class="field" bind:value={v.driver} aria-label={t(`Uso de la partición ${i + 1}`, `Use of partition ${i + 1}`)}>
                      <option value="vfio-pci">{t('Máquina virtual', 'Virtual machine')}</option>
                      <option value="xe">{t('Host o contenedor', 'Host or container')}</option>
                      <option value="none">{t('Sin asignar', 'Unassigned')}</option>
                    </select>
                  </td>
                  <td class="small" data-label={t('La usa', 'Used by')}>
                    {#each g.vfs[i]?.users ?? [] as u}<span class="user">{userName(u)}{#if !u.running}{' '}<span class="muted">({t('apagada', 'off')})</span>{/if}</span>{:else}{#if g.vfs[i]}<span class="muted">{t('Libre, en', 'Free, at')} <span class="mono">{g.vfs[i].bdf}</span></span>{:else}<span class="muted">–</span>{/if}{/each}
                  </td>
                </tr>
              {/each}
              <tr>
                <td></td>
                <td class="host">Host</td>
                <td class="num" data-label={t('Memoria (MiB)', 'Memory (MiB)')}>{num(Math.max(free, 0))} <span class="muted small">{t('libres', 'free')}</span></td>
                <td data-label={t('Prioridad', 'Priority')}>
                  <select class="field" bind:value={draft.hostQuantumMs} disabled={!g.sriov.canSched} aria-label={t('Prioridad del host', 'Priority of the host')}>
                    {#each turns as p (p.ms)}<option value={p.ms}>{p.name()}</option>{/each}
                    {#if !turns.some((p) => p.ms === draft.hostQuantumMs)}<option value={draft.hostQuantumMs}>{priority(draft.hostQuantumMs)}</option>{/if}
                  </select>
                </td>
                <td></td>
                <td></td>
              </tr>
            </tbody>
          </table>
        </div>

        {#if over}
          <Notice level="danger" title={t(`Te pasas en ${mib(reserve - free)}`, `Over by ${mib(reserve - free)}`)}>
            <p>{t(`La tarjeta puede repartir ${mib(usable)} y el host necesita al menos ${mib(reserve)}.`, `The card can share out ${mib(usable)} and the host needs at least ${mib(reserve)}.`)}</p>
          </Notice>
        {/if}
        {#if window && draft.vfs.some((v) => v.vramMib > window)}
          <Notice level="warn" title={t(`Alguna partición es mayor que su ventana de ${mib(window)}`, `Some partition is larger than its ${mib(window)} window`)} help={t(`Con ${draft.vfs.length} particiones, el procesador de cada VM ve ${mib(window)} de memoria de vídeo de una vez. Con menos particiones la ventana crece.`, `With ${draft.vfs.length} partitions, each VM's processor sees ${mib(window)} of video memory at a time. With fewer partitions the window grows.`)}>
            <p>{t('En una partición así fallan algunos programas de Linux (vídeo por hardware, OpenVINO, Mesa). Con Windows no hay datos. Para evitarlo, baja su memoria o haz menos particiones.', 'In a partition like that, some Linux programs fail (hardware video, OpenVINO, Mesa). There is no data for Windows. To avoid it, lower its memory or make fewer partitions.')}</p>
          </Notice>
        {/if}

        <details bind:open={advanced}>
          <summary>{t('Ajuste fino de los turnos', 'Fine-tuning of the turns')}</summary>
          <div class="stack tight inner">
            <label class="stack tight">
              <span>{t('Turno normal', 'Normal turn')}</span>
              <select class="field patience" aria-describedby="why-pace" value={pace} onchange={(e) => setPace(Number(e.currentTarget.value))} disabled={!g.sriov.canSched}>
                {#each paces as p (p.ms)}<option value={p.ms}>{p.name()}</option>{/each}
                {#if !paces.some((p) => p.ms === pace)}<option value={pace}>{num(pace)} ms</option>{/if}
              </select>
            </label>
            {@render why('why-pace', paces.find((p) => p.ms === pace)?.why)}
            <label class="stack tight">
              <span>{t('Espera máxima si una partición no suelta la GPU', 'Maximum wait if a partition holds the GPU')}</span>
              <select class="field patience" aria-describedby="why-wait" value={commonTimeout} onchange={(e) => timeout(Number(e.currentTarget.value))} disabled={!g.sriov.canSched}>
                {#each timeouts as o (o.us)}<option value={o.us}>{o.name()}</option>{/each}
                {#if !timeouts.some((o) => o.us === commonTimeout)}<option value={commonTimeout}>{commonTimeout < 0 ? t('Distinta en cada una', 'Different for each') : `${num(commonTimeout / 1000)} ms`}</option>{/if}
              </select>
            </label>
            {@render why('why-wait', timeouts.find((o) => o.us === commonTimeout)?.why)}
            {#if g.sriov.canSched && !unbounded}
              <p class="small {wait > 2000 ? 'warn' : 'muted'}">
                {t(`Espera máxima: ${num(wait)} ms.`, `Worst-case wait: ${num(wait)} ms.`)}
                {#if wait > 2000}{' '}{t('Windows reinicia el driver gráfico si pasa de unos 2 segundos.', 'Windows restarts its graphics driver after about 2 seconds.')}{/if}
              </p>
            {/if}
          </div>
        </details>
      {:else if !blank || !presets.value?.length}
        <p class="muted">{t('Sin particiones, el host usa la tarjeta entera. Elige un reparto de ejemplo o añade una.', 'With no partitions, the host uses the whole card. Pick an example split or add one.')}</p>
      {/if}

      {#if !g.sriov.canVram}
        <Notice level="warn" title={t('Este kernel no deja elegir la memoria de cada una', 'This kernel does not let you choose the memory of each one')}><p>{tx(g.sriov.reason)}</p></Notice>
      {/if}
      {#if running}
        <Notice title={t('Particiones en uso', 'Partitions in use')} help={t('Los nombres y las prioridades se pueden cambiar en marcha. Para cambiar la memoria o el uso de una partición, apaga esa máquina; para cambiar cuántas hay, apágalas todas.', 'Names and priorities can be changed while running. To change the memory or use of a partition, shut down that machine; to change how many there are, shut them all down.')}>
          <p>{t(`En marcha: ${running}. Apágalas para cambiar memoria, uso o cantidad.`, `Running: ${running}. Shut them down to change memory, use or count.`)}</p>
        </Notice>
      {/if}

      <div class="row foot">
        {#if draft.vfs.length}
          <button class="btn primary" disabled={over || draft.vfs.length > g.totalVfs || kept || app.planning} onclick={() => app.propose({ kind: 'sriov.apply', gpu: g.bdf, sriov: $state.snapshot(draft) as SRIOVConfig }, () => draft)}>{same && !kept ? t('Guardar este reparto', 'Save this split') : t('Revisar y aplicar', 'Review and apply')}</button>
        {/if}
        {#if changed}<button class="btn" onclick={discard}>{t('Descartar cambios', 'Discard changes')}</button>{/if}
        {#if kept && atBoot?.ours}<span class="small muted">{t('Ya está así, y Cefiro lo repite en cada arranque', 'It is already like this, and Cefiro repeats it at every boot')}</span>
        {:else if kept}<span class="small muted">{t('Ya está así', 'It is already like this')}</span>
        {:else if atBoot?.ours && draft.vfs.length && !same}<span class="small muted">{t('Cefiro lo repite en cada arranque', 'Cefiro repeats it at every boot')}</span>{/if}
        {#if g.vfs.length || g.sriov.desired}<button class="btn quiet remove" disabled={app.planning} onclick={() => app.propose({ kind: 'sriov.disable', gpu: g.bdf }, () => draft)}>{g.vfs.length ? t('Quitar todas las particiones', 'Remove all partitions') : t('Quitar el reparto guardado', 'Remove the saved split')}</button>{/if}
      </div>
    </section>
  {/if}
</Page>

<style>
  .split {
    gap: 18px;
  }
  .split .helped,
  .first h3 {
    margin-bottom: 8px;
  }
  .examples {
    margin-top: 16px;
  }
  /* Its own buttons are at its sides. */
  .count {
    width: 64px;
    text-align: center;
    appearance: textfield;
  }
  .count::-webkit-inner-spin-button {
    display: none;
  }
  .stepper {
    display: inline-flex;
    align-items: stretch;
    margin: 0 8px;
  }
  .stepper .btn:first-child {
    border-radius: 8px 0 0 8px;
  }
  .stepper .btn:last-child {
    border-radius: 0 8px 8px 0;
  }
  .stepper .count {
    border-radius: 0;
    margin-inline: -1px;
    position: relative;
  }
  .stepper .btn:focus-visible {
    z-index: 1;
  }
  :global(.notice:has(.persist) > div) {
    max-width: none;
  }
  .dot {
    display: grid;
    place-items: center;
    width: 24px;
    height: 36px;
    border-left: 4px solid var(--c);
    border-radius: 4px;
    background: color-mix(in srgb, var(--c) 20%, var(--surface));
    font-size: 13px;
    font-weight: 560;
    forced-color-adjust: none;
  }
  td {
    vertical-align: middle;
  }
  .name {
    min-width: 152px;
  }
  .mem {
    width: 112px;
  }
  select.field {
    min-width: 116px;
  }
  .patience {
    max-width: 360px;
  }
  .user {
    display: block;
    overflow-wrap: anywhere;
  }
  .inner {
    margin-top: 12px;
    padding-left: 28px;
    gap: 16px;
  }
  .warn {
    color: var(--warning-ink);
  }
  .persist {
    gap: 8px 16px;
  }
  :global(.notice:has(.persist)) {
    align-items: center;
  }
  .btn.remove {
    margin-left: auto;
    color: var(--critical-ink);
  }
  .foot:not(:has(*)) {
    display: none;
  }
  @media (max-width: 760px) {
    .stepper {
      margin: 0;
    }
  }
  /* Where the table does not fit, each partition is a small form instead of a row. */
  .box {
    container-type: inline-size;
    margin: 0 calc(-1 * var(--pad));
  }
  .vfs {
    border-bottom: 1px solid var(--line);
  }
  .vfs :is(th, td):first-child {
    padding-left: var(--pad);
  }
  .vfs :is(th, td):last-child {
    padding-right: var(--pad);
  }
  .vfs td {
    padding-block: 8px;
  }
  @container (min-width: 881px) {
    .vfs td:nth-child(4) .field {
      min-width: 132px;
    }
    .vfs td:nth-child(5) .field {
      min-width: 208px;
    }
  }
  @container (max-width: 880px) {
    .vfs,
    .vfs tbody {
      display: block;
    }
    .vfs thead {
      display: none;
    }
    .vfs tr {
      display: grid;
      grid-template-columns: 24px repeat(2, minmax(0, 1fr));
      gap: 8px 12px;
      padding: 16px var(--pad);
      border-top: 1px solid var(--line);
    }
    .vfs td:nth-child(n) {
      padding: 0;
      border: 0;
    }
    .vfs td:first-child {
      grid-row: span 4;
    }
    .vfs td:empty:not(:first-child) {
      display: none;
    }
    .vfs td[data-label]::before {
      content: attr(data-label);
      display: block;
      color: var(--ink-2);
      font-size: 13px;
    }
    .vfs .dot {
      height: 100%;
    }
    .vfs .field {
      width: 100%;
      min-width: 0;
    }
    .vfs select.field {
      padding: 4px 26px 4px 12px;
    }
    .vfs td:is(:nth-child(2), :nth-child(5), :nth-child(6)) {
      grid-column: 2 / -1;
    }
    .vfs tr:last-child td:first-child {
      grid-row: span 2;
    }
    .host {
      font-weight: 560;
    }
  }
  /* With room for it, all the fields share a line. */
  @container (min-width: 640px) and (max-width: 880px) {
    .vfs tr {
      grid-template-columns: 24px minmax(0, 1fr) 88px 132px 216px;
    }
    .vfs td:is(:nth-child(2), :nth-child(5)) {
      grid-column: auto;
    }
    .vfs td:first-child {
      grid-row: span 2;
    }
    .vfs td:nth-child(6)::before {
      display: inline;
      margin-right: 8px;
    }
    .vfs .user {
      display: inline;
      margin-right: 4px;
    }
    .vfs .user:not(:last-child)::after {
      content: ',';
    }
    .vfs tr:last-child td:first-child {
      grid-row: auto;
    }
  }
</style>
