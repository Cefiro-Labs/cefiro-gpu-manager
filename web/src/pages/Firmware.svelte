<script lang="ts">
  import { api, errorText, get, post } from '../lib/api'
  import { app, in5s, resource } from '../lib/app.svelte'
  import { candidates, rows, type Row } from '../lib/firmware'
  import { componentName, componentTech, day, isAside, mib, num, size, when } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { Candidate, Component, FirmwareState, FWPreset, FWPresetPart, Image, Profile } from '../lib/types'
  import { holders, userName } from '../lib/vf'
  import Changes from '../ui/Changes.svelte'
  import Choice from '../ui/Choice.svelte'
  import Help from '../ui/Help.svelte'
  import Icon from '../ui/Icon.svelte'
  import Notice from '../ui/Notice.svelte'
  import Page from '../ui/Page.svelte'
  import Pill from '../ui/Pill.svelte'

  const bdf = $derived(app.gpu?.bdf)
  const status = resource<FirmwareState>(() => (bdf ? `gpus/${bdf}/firmware` : null))
  const images = resource<Image[]>(() => 'firmware/images')
  const backups = resource<string[]>(() => (bdf ? `gpus/${bdf}/backups` : null))
  const fw = $derived(status.value)
  const profile = $derived(fw?.profile)
  const rescue = $derived(!!fw?.available && !!app.gpu?.survivability)

  const components: Component[] = ['fwcode', 'opromcode', 'opromdata', 'fwdata']
  const what = $derived<Record<Component, string>>({
    fwcode: t('El programa que gobierna la tarjeta: ventilador, energía y estabilidad', 'The program that runs the card: fan, power and stability'),
    opromcode: t('Lo que da imagen antes de que arranque el sistema', 'What gives a picture before the system starts'),
    opromdata: t('Los ajustes de esa imagen de arranque para tu modelo', 'The settings of that boot picture for your model'),
    fwdata: t('Cuántas particiones admite y qué límites declara: aquí vive la «golden»', 'How many partitions it takes and which limits it declares: the “golden” lives here'),
  })
  const lateWhy = $derived(t('Las que dicen «Posterior a Cefiro» salieron después de esta versión de la app. Cefiro solo las conoce por su origen, LVFS o Intel, y no las recomienda hasta que lleven al menos tres meses publicadas.', 'Those marked “Newer than Cefiro” came out after this version of the app. Cefiro knows them only for where they came from, LVFS or Intel, and does not advise them until they have been out for at least three months.'))
  const lockWhy = $derived(t('El bloqueo evita cambiar por descuido lo que decide cuántas particiones hay.', 'The lock prevents changing by accident what decides how many partitions there are.'))
  const copyWhy = $derived(t('Tarda unos segundos y no cambia nada. Guarda en un archivo todo lo que la tarjeta lleva grabado.', 'It takes a few seconds and changes nothing. It saves to a file everything the card has stored.'))
  const copyFor = $derived(t('Sirve para reparar la tarjeta con un programador externo si algo saliera mal. Desde aquí no se puede restaurar.', 'It serves to repair the card with an external programmer if something went wrong. It cannot be restored from here.'))
  const library = $derived(candidates(fw))
  const of = (c: Component) => library.filter((x) => x.image.component === c)
  const installed = (c: Component) => fw?.parts?.find((p) => p.component === c)?.version ?? '–'

  let picked = $state<Record<string, string>>({})
  // In rescue mode the FW code goes first and alone: the rest waits for the power cut.
  const cure = $derived(rescue ? library.filter((c) => c.recommended && c.verdict === 'upgrade' && c.image.component === 'fwcode') : [])
  // The same version cannot be written, but in rescue mode its plan tells what other way out there is.
  const eligible = (x: Candidate) => (x.verdict !== 'same' || rescue) && x.verdict !== 'incompatible' && !(x.image.component === 'fwdata' && fw?.protected)
  const chosen = $derived(components.flatMap((c) => of(c).filter((x) => x.image.sha256 === picked[c] && eligible(x)).map((x) => x.image.sha256)))
  const changes = (c: Component) => !!picked[c] && chosen.includes(picked[c])
  // The installed one stands for leaving the part alone, except when it can be picked too.
  const keeps = (r: Row) => r.installed && !(rescue && r.image)
  // What is picked lasts until it is written or another card is chosen.
  $effect(() => {
    void app.applied('firmware.flash', bdf)
    picked = {}
  })
  // Nobody tells when a write that is not a job of Cefiro ends: look until it does.
  const writing = $derived(!!fw?.writing)
  $effect(() => in5s(writing && !status.loading, status.reload))
  // The profiles: a purpose, and what it takes in each part.
  const presets = $derived(fw?.presets ?? [])
  let asked = $state('')
  const at = $derived(asked === 'custom' || presets.some((p) => p.id === asked) ? asked : ((presets.find((p) => p.recommended) ?? presets[0])?.id ?? 'custom'))
  const preset = $derived(presets.find((p) => p.id === at))
  const dataOf = (p: FWPreset) => p.parts.find((x) => x.component === 'fwdata')
  const locked = (x?: FWPresetPart) => x?.component === 'fwdata' && x.status === 'change' && !!fw?.protected
  const pending = (p: FWPreset) => p.parts.filter((x) => x.status === 'change' && !locked(x))
  /** What the button writes for a part: the first of the two steps, where it takes two. */
  const next = (x: FWPresetPart) => x.via ?? x
  /** Both steps are downloaded before the first one, so that nobody ends up halfway. */
  const lacking = (x: FWPresetPart) => !x.sha256 || !next(x).sha256
  const twoSteps = (p: FWPreset) => pending(p).some((x) => x.via)
  /** A part that cannot be written now is not a part that is already there. */
  const stuck = (p: FWPreset) => p.parts.find((x) => x.status === 'blocked')
  /** The golden is not among what the button writes. */
  const withoutGolden = (p: FWPreset) => p.id === 'flexible' && (locked(dataOf(p)) || dataOf(p)?.status === 'blocked')
  const writes = (p: FWPreset) => pending(p).map((x) => `${x.component} ${x.version} ${x.vfs} ${!!x.via}`).join()
  /** The profile before this one that would write the same. */
  const twin = (p: FWPreset) => presets.slice(0, presets.indexOf(p)).find((o) => writes(o) === writes(p))
  /** Another configuration is written, and the one in use goes with the next restart. */
  const waits = $derived(!!fw?.restartPending?.includes('fwdata'))
  const both = (p: FWPreset) => !!p.also?.includes('stable')
  const presetName = (p: FWPreset) =>
    p.id === 'flexible' ? t('Máxima flexibilidad', 'Most flexible') : both(p) ? t('Más nueva y estable', 'Newest and stable') : p.id === 'newest' ? t('Más nueva', 'Newest') : t('Estable', 'Stable')
  const presetLead = (p: FWPreset) =>
    p.id === 'flexible'
      ? t('Para repartir la tarjeta entre muchas máquinas a la vez', 'To split the card among many machines at once')
      : both(p)
        ? t('Lo último que ha publicado Intel', 'The latest Intel has published')
        : p.id === 'newest'
          ? t('Lo último que ha publicado Intel, aunque sea de hace poco', 'The latest Intel has published, even if it is recent')
          : t('Lo último que lleva al menos tres meses en circulación', 'The latest that has been out for at least three months')
  const presetHelp = (p: FWPreset) => (both(p) ? t('Hoy la más nueva es también la estable: lleva más de tres meses en circulación.', 'Today the newest is also the stable one: it has been out for over three months.') : '')
  const row = (c: FWPreset['changes'][number]) => `${tx(c.label)}: ${tx(c.before)} → ${tx(c.after)}`
  const count = (n: number) => (n === 1 ? t('1 partición', '1 partition') : t(`${n} particiones`, `${n} partitions`))
  function pros(p: FWPreset): string[] {
    const d = dataOf(p)
    if (p.id === 'flexible') {
      const rest = t('El resto de piezas, con lo último de Intel', 'The rest of the parts, with the latest from Intel')
      if (d?.status === 'blocked') return [rest]
      const all = t(`${d?.vfs} particiones, el máximo que se conoce`, `${d?.vfs} partitions, the most that is known`)
      return [d?.via ? t(`${all}, tras el segundo paso`, `${all}, after the second step`) : all, ...(b50 ? [t('Sin el freno a 60 °C, según cuentan varios dueños (Intel no lo ha confirmado)', 'No slowdown at 60 °C, as several owners tell (Intel has not confirmed it)')] : []), rest]
    }
    if (d?.status === 'blocked') return []
    if (d?.status === 'change') return locked(d) ? [] : [count(d.vfs), ...p.changes.filter((c) => c.effect === 'gain').map(row)]
    if (d?.status !== 'same') return [t('Tu configuración se queda como está', 'Your configuration stays as it is')]
    return [waits ? t(`${count(d.vfs)}, cuando reinicies`, `${count(d.vfs)}, once you restart`) : t(`${count(d.vfs)}, como ahora`, `${count(d.vfs)}, as now`)]
  }
  const lost = (p: FWPreset) => p.changes.filter((c) => c.effect === 'loss').map(row)
  /** What writing a part takes away. The FWDATA has its own list, if anything is known of it,
   * and the golden brings back what the main firmware may cost. */
  const loss = (p: FWPreset, x: FWPresetPart) =>
    (x.component === 'fwdata' ? lost(p).length : x.component === 'fwcode' && pending(p).some((y) => next(y).golden)) ? '' : tx(next(x).loss)
  function cons(p: FWPreset): string[] {
    const todo = pending(p)
    return [
      ...(p.id === 'flexible' && dataOf(p)?.status !== 'blocked' ? [t('Intel no da soporte a tantas particiones', 'Intel does not support that many partitions')] : []),
      ...(todo.some((x) => x.component === 'fwdata') ? lost(p) : []),
      ...todo.filter((x) => loss(p, x)).map((x) => `${componentName(x.component)}: ${loss(p, x).charAt(0).toLowerCase()}${loss(p, x).slice(1)}`),
    ]
  }
  /** Whoever wants to change a detail starts from the profile that was chosen, and only from
   * what it would write now: unlocking the configuration is not choosing another one. */
  function byHand() {
    if (preset) picked = Object.fromEntries(pending(preset).filter((x) => next(x).sha256).map((x) => [x.component, next(x).sha256]))
    asked = 'custom'
  }
  /** The copy is asked for among what comes before writing, while there is none. */
  const copyFirst = $derived(!!preset && !!fw?.available && !fw.hasBackup && pending(preset).length > 0)
  /** Nothing to start from: no profile, and no image that the card would take. */
  const empty = $derived(!!fw && !presets.length && !library.some((c) => c.verdict !== 'incompatible'))
  const users = $derived(app.gpu ? [...new Set(holders(app.gpu).map((x) => userName(x.u)))] : [])
  const flash = (list: string[]) => bdf && app.propose({ kind: 'firmware.flash', gpu: bdf, images: list })

  /** Two FWDATA may share a version: what tells them apart is said aloud too. */
  const spoken = (i: { version: string; golden?: boolean; vfs?: number }) =>
    [i.version, i.golden ? 'Golden' : '', i.vfs === undefined ? '' : t(`${i.vfs} particiones`, `${i.vfs} partitions`)].filter(Boolean).join(', ')
  /** What a configuration declares besides its partitions, so that nobody looks for it in another image. */
  const limits = (p?: Profile | null) => {
    if (!p?.limitsKnown) return []
    const all = [p.tempMax ? `${p.tempMin}–${p.tempMax} °C` : '', p.powerMaxW ? `${num(p.powerMinW)}–${num(p.powerMaxW)} W` : ''].filter(Boolean)
    return all.length ? [t('declara', 'declares') + ' ' + all[0], ...all.slice(1)] : [t('no declara rangos', 'declares no ranges')]
  }
  // The rare configuration that brings it all, on the card or in the library.
  const golden = $derived([profile, ...library.filter((c) => c.image.known && c.verdict !== 'incompatible').map((c) => c.image.profile)].find((p) => p?.golden && p.limitsKnown && p.tempMax))
  // Only this card has public configurations that slow it down at 60 °C.
  const b50 = $derived(app.gpu?.device === 'e212')
  const imageName = (i: Image) => spoken({ version: i.version, golden: i.known && i.profile?.golden, vfs: i.profile?.vfs })

  const verdict = (c: Candidate) =>
    ({
      upgrade: { tone: 'plain', text: installed(c.image.component) === '–' ? t('Disponible', 'Available') : t('Más nueva', 'Newer') },
      same: { tone: 'plain', text: t('Misma versión', 'Same version') },
      older: { tone: 'plain', text: t('Más antigua', 'Older') },
      sidegrade: { tone: 'warn', text: t('Cambia la configuración', 'Changes the configuration') },
      incompatible: { tone: 'bad', text: t('No es para esta tarjeta', 'Not for this card') },
    } as const)[c.verdict]

  async function reread() {
    try {
      await get(`gpus/${bdf}/firmware?refresh=1`)
      await status.reload()
    } catch (e) {
      app.fail(e)
    }
  }
  let protecting = $state(false)
  async function protect(on: boolean) {
    const target = bdf
    if (!target || protecting) return
    protecting = true
    try {
      await post(`gpus/${target}/firmware/protect`, { protected: on })
      if (bdf !== target) return
      if (on) delete picked.fwdata // or unlocking would choose it again
      await status.reload()
    } catch (e) {
      app.fail(e)
    } finally {
      protecting = false
    }
  }

  let uploading = $state('')
  let uploadError = $state('')
  async function upload(input: HTMLInputElement) {
    const files = [...(input.files ?? [])]
    input.value = ''
    if (!files.length) return
    uploadError = ''
    const errors: string[] = []
    for (const f of files) {
      uploading = f.name
      try {
        await api('POST', `firmware/images?name=${encodeURIComponent(f.name)}`, f)
      } catch (e) {
        errors.push(`${f.name}: ${errorText(e)}`)
      }
    }
    uploadError = errors.join(' · ')
    uploading = ''
    app.epoch++
  }
  async function remove(i: Image) {
    if (!confirm(t(`¿Borrar ${componentTech(i.component)} ${imageName(i)} de la biblioteca?`, `Delete ${componentTech(i.component)} ${imageName(i)} from the library?`))) return
    try {
      await api('DELETE', `firmware/images/${i.sha256}`)
      app.epoch++
    } catch (e) {
      app.fail(e)
    }
  }
</script>

{#snippet line(c: Component, r: Row)}
  {const x = $derived(r.image)}
  {#if keeps(r)}
    <input type="radio" name={c} aria-label={t(`Dejar la ${spoken(r)}`, `Keep ${spoken(r)}`)} checked={!changes(c)} onclick={(e) => e.stopPropagation()} onchange={() => delete picked[c]} />
  {:else if x}
    <input type="radio" name={c} aria-label={t(`Elegir ${spoken(r)}`, `Choose ${spoken(r)}`)} disabled={!eligible(x)} checked={chosen.includes(x.image.sha256)} onclick={(e) => e.stopPropagation()} onchange={() => (picked[c] = x.image.sha256)} />
  {/if}
  <span class="mono">{r.version}</span>
  <span class="tags">
    {#if r.golden}<Pill tone="accent">Golden</Pill>{/if}
    {#if r.installed}<Pill tone="plain">{t('Instalada', 'Installed')}</Pill>{:else if x}{const v = $derived(verdict(x))}<Pill tone={v.tone}>{v.text}</Pill>{/if}
    {#if x?.image.late}{@render late()}{/if}
    {#if rescue && x?.verdict === 'same'}<span class="small muted">{t('igsc no la escribe otra vez', 'igsc does not write it again')}</span>{/if}
    {#if r.advised}<Pill tone="good">{t('Recomendada', 'Recommended')}</Pill>{/if}
  </span>
  {#if c === 'fwdata'}<span class="small muted num">{#each [t(`${r.vfs ?? '?'} particiones`, `${r.vfs ?? '?'} partitions`), ...limits(r.profile)] as x, i}{i ? ' · ' : ''}<span class="whole">{x}</span>{/each}</span>{/if}
{/snippet}

{#snippet late()}<Pill>{t('Posterior a Cefiro', 'Newer than Cefiro')}</Pill>{/snippet}

<Page
  icon="firmware"
  title="Firmware"
  help={t('Son cuatro piezas independientes: puedes actualizar unas y dejar otras como están. Antes de escribir nada verás qué ganas y qué pierdes.', 'It has four independent parts: you can update some and leave the others alone. Before anything is written you will see what you gain and what you lose.')}
>
  {#snippet actions()}
    {#if cure.length}
      <!-- Not the filled one once something is chosen below: it does not count that. -->
      <button class={['btn', !chosen.length && 'primary']} disabled={app.planning} onclick={() => flash(cure.map((c) => c.image.sha256))}>{t('Escribir el firmware principal', 'Write the main firmware')}</button>
    {/if}
  {/snippet}

  {#if status.error}<Notice level="danger" title={status.error} />{/if}
  {#if fw && !fw.available}
    <Notice level="warn" title={t('Ahora no se puede leer ni escribir el firmware', 'The firmware cannot be read or written right now')}><p>{tx(fw.reason)}</p></Notice>
  {:else if fw && tx(fw.reason)}
    <Notice level="warn"><p class="lines">{tx(fw.reason)}</p></Notice>
  {/if}
  {#if rescue && !fw?.parts?.length}
    <Notice level="warn" title={t('La tarjeta no dice qué versiones lleva', 'The card does not say which versions it has')}>
      <p>{t('Mientras no las diga, igsc no escribe nada en ella. Apaga el equipo, desconecta la corriente 30 segundos, enciéndelo y vuelve a leerlas.', 'Until it does, igsc writes nothing to it. Shut the machine down, unplug it for 30 seconds, turn it on and read them again.')}</p>
      <div><button class="btn small" disabled={status.loading} onclick={reread}><Icon name="refresh" /> {t('Leer otra vez', 'Read again')}</button></div>
    </Notice>
  {/if}
  {#if fw?.coldBootPending?.length}
    {const names = $derived([...fw.coldBootPending, ...(fw.restartPending ?? [])].map(componentName).join(', '))}
    <Notice level="warn" title={t('Hay firmware escrito que todavía no está en marcha', 'Some firmware is written but not running yet')}>
      <p>{t(`${names}: apaga el equipo, desconecta la corriente 30 segundos y vuelve a encenderlo. Reiniciar no basta.`, `${names}: shut the machine down, unplug it for 30 seconds and turn it on again. A reboot is not enough.`)}</p>
    </Notice>
  {:else if fw?.restartPending?.length}
    {const names = $derived(fw.restartPending.map(componentName).join(', '))}
    <Notice level="warn" title={t('Hay firmware escrito que todavía no está en marcha', 'Some firmware is written but not running yet')}>
      <p>{t(`${names}: basta con reiniciar el equipo. No hace falta cortar la corriente.`, `${names}: restarting the machine is enough. There is no need to cut the power.`)}</p>
    </Notice>
  {/if}

  {#if presets.length}
    <div class="choices" role="radiogroup" aria-label={t('Perfiles de firmware', 'Firmware profiles')}>
      {#each presets as p (p.id)}
        {const n = $derived(pending(p).length)}
        <Choice group="preset" value={p.id} title={presetName(p)} lead={presetLead(p)} help={presetHelp(p)} yes={pros(p)} no={cons(p)} on={at === p.id} onpick={() => (asked = p.id)}>
          {#snippet pills()}
            {#if p.id === 'flexible'}<Pill tone="accent">Golden</Pill>{/if}
            {#if !n && !locked(dataOf(p)) && !stuck(p)}<Pill>{t('Ya la tienes', 'You have it')}</Pill>{:else if p.recommended && !stuck(p)}<Pill tone="good">{t('Recomendada', 'Recommended')}</Pill>{/if}
          {/snippet}
          {#if locked(dataOf(p))}
            <span class="held small"><Icon name="lock" /><span>{p.id === 'flexible' ? t('Configuración bloqueada: desbloquéala para cambiarla', 'Configuration locked: unlock it to change it') : t(`Bloqueada: se queda la tuya${profile && profile.vfs >= 0 ? ` (${count(profile.vfs)})` : ''}`, `Locked: yours stays${profile && profile.vfs >= 0 ? ` (${count(profile.vfs)})` : ''}`)}</span></span>
          {/if}
          {#if dataOf(p)?.via}
            <span class="held small"><Icon name="info" /><span>{t(`Son dos pasos: primero la ${dataOf(p)?.via?.version} y, cuando el equipo vuelva a arrancar, la golden`, `It takes two steps: first ${dataOf(p)?.via?.version} and, once the machine has started again, the golden`)}</span></span>
          {/if}
          {#if stuck(p)}<span class="held small"><Icon name="info" /><span>{tx(stuck(p)?.why)}</span></span>{/if}
          {#if n}
            {const o = $derived(twin(p))}
            <span class="small muted">{n === 1 ? t('1 pieza por actualizar', '1 part to update') : t(`${n} piezas por actualizar`, `${n} parts to update`)}{#if o}{n === 1 ? t(`, la misma que en «${presetName(o)}»`, `, the same as in “${presetName(o)}”`) : t(`, las mismas que en «${presetName(o)}»`, `, the same as in “${presetName(o)}”`)}{/if}</span>
          {/if}
        </Choice>
      {/each}
      <Choice group="preset" value="custom" title={t('A medida', 'Custom')} lead={t('Tú eliges la versión de cada una de las cuatro piezas', 'You choose the version of each of the four parts')} yes={[t('Parte del perfil que tengas elegido', 'Starts from the profile you have chosen'), t('Admite archivos que subas tú', 'Takes files that you upload')]} on={at === 'custom'} onpick={byHand} />
    </div>
    {#if tx(fw?.boardNote)}<p class="small muted note">{tx(fw?.boardNote)}</p>{/if}
  {/if}

  {#if preset && fw}
    {const todo = $derived(pending(preset))}
    <section class="panel stack does">
      <div class="helped">
        <h2>{t('Cambios previstos', 'Proposed changes')}</h2>
        <Help about={t('Cambios previstos', 'Proposed changes')}>
          <ul>{#each components as c (c)}<li><strong>{componentName(c)}</strong>{`: ${what[c]}`}</li>{/each}</ul>
          <p>{t('Para cambiar solo alguna, elige «A medida».', 'To change only some of them, choose “Custom”.')}</p>
        </Help>
      </div>
      <ul class="rows">
        {#each preset.parts as x (x.component)}
          <li>
            <span class="what">
              {componentName(x.component)} <span class="small muted">{componentTech(x.component)}</span>
              {#if x.via && !locked(x)}<Help about={componentName(x.component)} text={t(`La golden y la que llevas tienen el mismo número, ${x.version}, y no se puede escribir una encima de la otra. Por eso son dos pasos. El bloqueo vuelve solo después de cada uno.`, `The golden and the one you have share the number ${x.version}, and one cannot be written over the other. That is why there are two steps. The lock comes back by itself after each one.`)} />{/if}
            </span>
            <div class="stack tight">
              <p class="row">
                {#if x.status === 'change' && !locked(x)}<span class="mono"><span class="muted">{x.now || '–'}</span> <span aria-label={t('pasa a', 'becomes')}>→</span> {next(x).version}</span>
                {:else}<span class="mono">{x.now || '–'}</span>{/if}
                {#if x.component === 'fwdata' && (x.status === 'change' && !locked(x) ? next(x).golden : profile?.golden)}<Pill tone="accent">Golden</Pill>{/if}
                {#if x.via && !locked(x)}<Pill>{t('Paso 1 de 2', 'Step 1 of 2')}</Pill>{/if}
                <span class="small muted">
                  {#if locked(x)}{t('Bloqueada: se queda como está', 'Locked: it stays as it is')}
                  {:else if x.status === 'change'}{[next(x).published ? t(`Publicada el ${day(next(x).published)}`, `Published on ${day(next(x).published)}`) : '', next(x).sha256 ? '' : t('Falta descargarla', 'Still to be downloaded')].filter(Boolean).join('. ')}
                  {:else if x.status === 'same'}{t('Ya la tienes', 'You already have it')}
                  {:else if x.status === 'keep'}{t(`La tuya es más nueva que la ${x.version}: se queda`, `Yours is newer than ${x.version}: it stays`)}
                  {:else if x.status === 'none'}{tx(x.why)}{t(': se queda la que tiene', ': it keeps the one it has')}
                  {:else}{tx(x.why)}{/if}
                </span>
              </p>
              {#if x.status === 'blocked' && tx(x.fix)}<p class="small">{tx(x.fix)}</p>{/if}
              {#if todo.includes(x) && loss(preset, x)}<p class="small">{loss(preset, x)}</p>{/if}
              {#if x.component === 'fwdata' && x.status === 'change'}
                {#if locked(x)}
                  <p class="small">{t(`El perfil lleva la ${x.version}, con ${count(x.vfs)}.`, `The profile has ${x.version}, with ${count(x.vfs)}.`)}</p>
                {/if}
                {#if x.via}
                  <p class="small">{t(`Primero va la ${x.via.version}, que da ${count(x.via.vfs)}. Cuando el equipo haya vuelto a arrancar, esta misma página te ofrecerá el paso 2: la golden, con ${count(x.vfs)}. Antes tendrás que quitar otra vez el bloqueo.`, `First goes ${x.via.version}, which gives ${count(x.via.vfs)}. Once the machine has started again, this same page will offer you step 2: the golden, with ${count(x.vfs)}. You will have to remove the lock again first.`)}{#if lacking(x)}{' '}{t('Antes de empezar se descargan las dos.', 'Both are downloaded before starting.')}{/if}</p>
                {/if}
                {#if preset.changes.length}
                  <details open={!locked(x)}>
                    <summary class="small">{x.via ? t('Qué cambia al acabar los dos pasos', 'What changes after both steps') : locked(x) ? t('Qué cambiaría si la desbloqueas', 'What would change if you unlock it') : t('Qué cambia con ella', 'What changes with it')}</summary>
                    <Changes changes={preset.changes} />
                  </details>
                {/if}
                <div><button class="btn small" disabled={protecting} onclick={() => protect(!fw.protected)}><Icon name={fw.protected ? 'lock' : 'unlock'} /> {fw.protected ? t('Desbloquear la configuración', 'Unlock the configuration') : t('Dejar la mía y bloquearla', 'Keep mine and lock it')}</button></div>
              {/if}
            </div>
          </li>
        {/each}
        {#if tx(preset.problem)}<li><span class="what">{t('A tener en cuenta', 'Worth knowing')}</span><p>{tx(preset.problem)}</p></li>{/if}
        {#if todo.length}
          <li class="requirements">
            <span class="what"><Icon name="warn" />{t('Requisitos de la actualización', 'Update requirements')}</span>
            <ul class="asks">
              {#if users.length}<li>{t(`Apagar: ${users.join(', ')}`, `Shut down: ${users.join(', ')}`)}</li>{/if}
              <li><strong>{t('No apagues ni reinicies el equipo durante la escritura', 'Do not turn off or restart the machine while writing')}</strong></li>
              <li>{todo.some((x) => x.component === 'fwcode') ? t('Después: apagar y desenchufar 30 s', 'Afterwards: power off and unplug for 30 s') : t('Después: reiniciar el equipo', 'Afterwards: restart the machine')}</li>
              {#if twoSteps(preset)}<li>{t('Al arrancar, volver aquí para el paso 2 (golden)', 'After restart, return here for step 2 (golden)')}</li>{/if}
            </ul>
          </li>
          {#if copyFirst}
            <li>
              <span class="what">{t('Copia de la memoria', 'Copy of the memory')} <Help about={t('Copia de la memoria', 'Copy of the memory')} text={`${copyWhy}\n${copyFor}`} /></span>
              <div class="row">
                <span class="muted">{backups.value?.length ? t('De esta tarjeta todavía no tienes ninguna (las de abajo son de otra).', 'You have none of this card yet (those below are of another).') : t('Sin copia todavía.', 'No copy yet.')}</span>
                <button class="btn small" disabled={app.planning} onclick={() => bdf && app.propose({ kind: 'firmware.backup', gpu: bdf })}>{t('Hacer una copia', 'Make a copy')}</button>
              </div>
            </li>
          {/if}
        {/if}
      </ul>
      <div class="row foot">
        {#if preset.sources[0] && (todo.some(lacking) || stuck(preset))}
          {const s = $derived(preset.sources[0])}
          <button class="btn primary" disabled={app.planning} onclick={() => app.propose({ kind: 'firmware.fetch', source: s.id })}><Icon name="down" /> {t(`Descargar lo que falta (${size(s.bytes)})`, `Download what is missing (${size(s.bytes)})`)}</button>
          <span class="muted small">{t(`De ${s.name}. A la tarjeta no se le escribe nada todavía.`, `From ${s.name}. Nothing is written to the card yet.`)}</span>
        {:else}
          <button class="btn primary" disabled={app.planning || !fw.available || !todo.length || todo.some(lacking)} onclick={() => flash(todo.map((x) => next(x).sha256))}>{twoSteps(preset) ? t('Revisar el paso 1 de 2', 'Review step 1 of 2') : todo.length && withoutGolden(preset) ? t('Revisar los cambios, sin la golden', 'Review the changes, without the golden') : t('Revisar los cambios', 'Review the changes')}</button>
          {#if !todo.length}<span class="muted small">{stuck(preset) ? t('Ahora no se puede: arriba tienes el motivo', 'Not possible now: the reason is above') : locked(dataOf(preset)) ? t('Lo demás ya está así', 'The rest is already like this') : t('Ya está así', 'It is already like this')}</span>
          {:else if withoutGolden(preset) && !stuck(preset)}<span class="muted small">{t('Si también la quieres, desbloquea antes la configuración', 'If you want it too, unlock the configuration first')}</span>{/if}
        {/if}
      </div>
    </section>
  {/if}

  {#if at === 'custom'}
    {#if fw && (fw.available || fw.parts?.length)}
      <section class="parts">
        {#each components as c (c)}
          {const list = $derived(rows(fw, c, !!app.gpu?.survivability))}
          <article class="panel">
            <header>
              <div class="helped">
                <h2>{componentName(c)} <span class="small muted">{componentTech(c)}</span></h2>
                <Help about={componentName(c)}>
                  <p>{what[c]}</p>
                  {#if c === 'fwdata'}<p>{lockWhy}</p>{/if}
                  {#if list.some((r) => r.image?.image.late)}<p>{lateWhy}</p>{/if}
                </Help>
              </div>
              {#if c === 'fwdata' && fw.protected && list.some((r) => r.image && !keeps(r))}<p class="small held"><Icon name="lock" /><span>{t('Bloqueada.', 'Locked.')} <button class="link" disabled={protecting} onclick={() => protect(false)}>{t('Desbloquear', 'Unlock')}</button></span></p>{/if}
            </header>
            {#each list as r (r.image?.image.sha256 ?? '')}
              {const x = $derived(r.image)}
              {#if x}
                <details class="cand">
                  <summary>{@render line(c, r)}</summary>
                  <div class="stack tight inner">
                    {#if x.changes?.length}<Changes changes={x.changes} known={componentTech(c)} />{/if}
                    {#each x.notices ?? [] as n}{#if n.code === 'same-version' && x.verdict === 'same' && !rescue}<p class="small">{t('Es la que ya lleva la tarjeta: no hay nada que hacer con ella', 'It is the one the card already has: there is nothing to do with it')}</p>{:else if isAside(n)}<Notice title={tx(n.title)} help={tx(n.body)}>{#if tx(n.fix)}<p>{tx(n.fix)}</p>{/if}</Notice>{:else}<Notice level={n.level} title={tx(n.title)}><p>{tx(n.body)}</p>{#if tx(n.fix)}<p>{tx(n.fix)}</p>{/if}</Notice>{/if}{/each}
                    <p class="small muted">{x.image.build ? day(x.image.build) + ' · ' : ''}{(x.image.sources ?? []).slice(0, 2).join(' · ')}<br /><code>{x.image.sha256}</code></p>
                  </div>
                </details>
              {:else}
                <div class="cand"><div class="line">{@render line(c, r)}</div></div>
              {/if}
            {/each}
            {#if !of(c).length}<p class="small muted">{t('No hay imágenes de esta pieza en la biblioteca.', 'There are no images of this part in the library.')} <a href="#/downloads">{t('Ir a Descargas', 'Go to Downloads')}</a></p>
            {:else if !list.some((r) => r.image)}<p class="small muted">{t('Las imágenes de esta pieza que hay en la biblioteca no sirven para esta tarjeta', 'The images of this part in the library are not for this card')}</p>{/if}
            {#if changes(c) && !list.some(keeps)}<button class="link" onclick={() => delete picked[c]}>{t('No cambiar esta pieza', 'Leave this part alone')}</button>{/if}
          </article>
        {/each}
      </section>
      {#if chosen.length}
        <div class="bar panel row between">
          <span>{t(`${chosen.length} de 4 piezas elegidas. Las demás no se tocan.`, `${chosen.length} of 4 parts chosen. The rest stay as they are.`)}</span>
          <button class="btn primary" disabled={app.planning} onclick={() => flash(chosen)}>{t('Revisar qué cambiaría', 'Review what would change')}</button>
        </div>
      {/if}
    {:else if status.loading}
      <p class="muted">{t('Leyendo las versiones…', 'Reading the versions…')}</p>
    {/if}
  {/if}

  {#if fw && (profile || fw.available)}
    {const unknown = $derived(t('Desconocido', 'Unknown'))}
    {const none = $derived(t('Ninguno', 'None'))}
    <section class="panel stack">
      <div class="row between">
        <div class="row">
          <div class="helped">
            <h2>{t('Configuración de la tarjeta', 'Card configuration')} <span class="mono muted">{profile?.version}</span></h2>
            {#if profile?.golden}<Pill tone="accent">Golden</Pill>{/if}
            <Help about={t('Configuración de la tarjeta', 'Card configuration')}>
              {#if profile}
                <p>
                  {t('Los rangos son lo que declara el firmware, no lo que puedes elegir. El consumo se puede bajar con cualquier configuración, desde Linux 6.17, y nunca subir por encima del valor de arranque. Mover el límite de temperatura pide además un driver xe no oficial.', 'The ranges are what the firmware declares, not what you can choose. The power can be lowered with any configuration, from Linux 6.17 on, and never raised above its value at boot. Moving the temperature limit also takes an unofficial xe driver.')}
                  <a href="#/tuning">{t('Ver qué puedes ajustar', 'See what you can adjust')}</a>
                </p>
                {#if !profile.limitsKnown}<p>{t('Cefiro no sabe qué imagen lleva la tarjeta porque no está en su catálogo, o porque encajan varias que no coinciden.', 'Cefiro does not know which image the card carries because it is not in its catalogue, or because several fit and disagree.')}</p>
                {:else if !profile.exact}<p>{t('De las imágenes que encajan, solo se muestra aquello en lo que todas coinciden.', 'Of the images that fit, only what they all agree on is shown.')}</p>{/if}
              {/if}
              {#if golden}<p>{t('La golden es una sola imagen, y no se conoce otra que desbloquee nada más. El consumo, la frecuencia y el ventilador no dependen de ella.', 'The golden is a single image, and no other one is known to unlock anything else. The power, the clock and the fan do not depend on it.')}</p>{/if}
            </Help>
          </div>
          {#if app.gpu}<span class="small muted">{app.gpu.board ? t(`Placa de ${app.gpu.board}`, `Board from ${app.gpu.board}`) : t('Placa de un fabricante que Cefiro no conoce', 'Board from a maker that Cefiro does not know')} <span class="mono">{app.gpu.subVendor}:{app.gpu.subDevice}</span>{#if fw.label}{t(`, nota del fabricante: ${fw.label}`, `, maker's note: ${fw.label}`)}{/if}</span>{/if}
        </div>
        <button class="btn small" disabled={protecting} onclick={() => protect(!fw.protected)}>
          <Icon name={fw.protected ? 'lock' : 'unlock'} />
          {fw.protected ? t('Desbloquear', 'Unlock') : t('Bloquear', 'Lock')}
        </button>
      </div>
      {#if profile}
        <dl class="profile figures">
          <div><dt>{t('Particiones', 'Partitions')}</dt><dd>{profile.vfs < 0 ? unknown : profile.vfs}</dd></div>
          <div><dt>{t('Ventana de cada una', 'Window of each')}</dt><dd>{profile.vfBarMib > 0 ? mib(profile.vfBarMib) : profile.vfs ? unknown : '–'}</dd></div>
          <div><dt>{t('Rango de temperatura declarado', 'Declared temperature range')}</dt><dd>{!profile.limitsKnown ? unknown : profile.tempMax ? `${profile.tempMin}–${profile.tempMax} °C` : none}</dd></div>
          <div><dt>{t('Rango de consumo declarado', 'Declared power range')}</dt><dd>{!profile.limitsKnown ? unknown : profile.powerMaxW ? `${num(profile.powerMinW)}–${num(profile.powerMaxW)} W` : none}</dd></div>
        </dl>
        {#if !profile.limitsKnown}
          <p class="small muted">{t('No se sabe con certeza qué imagen lleva, ni qué rangos declara', 'There is no telling for sure which image it carries, nor which ranges it declares')}</p>
        {:else if !profile.exact}
          <p class="small muted">{t('Deducido de lo que declara la tarjeta: encaja más de una imagen', 'Inferred from what the card declares: more than one image fits')}</p>
        {/if}
      {:else}
        <p class="lead">{t('No se ha podido saber qué configuración lleva, así que tampoco qué se perdería al cambiarla. Deja esta pieza para el final.', 'There is no telling which configuration it carries, nor what would be lost by changing it. Leave this part for last.')}</p>
      {/if}
      {#if !fw.protected}
        {const where = $derived(presets.length ? t('A medida', 'Custom') : componentName('fwdata'))}
        <Notice level="warn" title={t('Se puede sustituir', 'It can be replaced')} help={t('Se bloquea sola después de cambiarla.', 'It locks itself after a change.')}><p>{t(`Ya se puede elegir otra en «${where}». Si al final no la cambias, vuelve a bloquearla.`, `Another one can now be chosen under “${where}”. If you end up not changing it, lock it again.`)}</p></Notice>
      {/if}
      {#if fw.fwupd.installed}
        {#if fw.fwupd.blocked}
          <p class="small muted">
            {t('El actualizador del sistema (fwupd) tiene prohibido tocar esta pieza.', 'The system updater (fwupd) is forbidden to touch this part.')}
            <button class="link" disabled={app.planning} onclick={() => app.propose({ kind: 'fwupd.guard', block: false })}>{t('Permitirlo', 'Allow it')}</button>
          </p>
        {:else if fw.rare}
          <Notice level={profile?.golden ? 'danger' : 'warn'} title={t('El actualizador del sistema podría cambiarla', 'The system updater could change it')} help={t('fwupd está instalado y la versión pública le parece más nueva.', 'fwupd is installed and the public version looks newer to it.')}>
            <p>{t('Un «fwupdmgr update» bastaría para perder esta configuración.', 'One “fwupdmgr update” would be enough to lose this configuration.')}</p>
            <div><button class="btn small" disabled={app.planning} onclick={() => app.propose({ kind: 'fwupd.guard', block: true })}>{t('Impedírselo', 'Prevent it')}</button></div>
          </Notice>
        {:else}
          <p class="small muted">
            {t('El actualizador del sistema (fwupd) puede cambiar esta pieza si sale una versión más nueva.', 'The system updater (fwupd) can change this part if a newer version comes out.')}
            <button class="link" disabled={app.planning} onclick={() => app.propose({ kind: 'fwupd.guard', block: true })}>{t('Impedírselo', 'Prevent it')}</button>
          </p>
        {/if}
      {/if}
    </section>
  {/if}

  {#if !copyFirst || backups.value?.length}
    <section class="panel stack">
      <div class="row between">
        <div class="helped">
          <h2>{t('Copia de la memoria', 'Copy of the memory')}</h2>
          <Help about={t('Copia de la memoria', 'Copy of the memory')} text={`${copyWhy}\n${copyFor}`} />
        </div>
        {#if !copyFirst}<button class="btn small" disabled={app.planning || !fw?.available} onclick={() => bdf && app.propose({ kind: 'firmware.backup', gpu: bdf })}>{t('Hacer una copia', 'Make a copy')}</button>{/if}
      </div>
      {#if backups.value?.length}
        <p class="small muted">{t('Descárgala y guárdala en otro equipo.', 'Download it and keep it on another machine.')}</p>
        <ul class="mono rows">{#each backups.value as b}<li><a href="/api/gpus/{bdf}/backups/{b}" download>{b}</a></li>{/each}</ul>
      {:else if backups.value}<p class="small muted">{t('Sin copia todavía.', 'No copy yet.')}</p>{/if}
    </section>
  {/if}

  <section class="panel stack">
    <div class="row between">
      <div class="helped">
        <h2>{t('Biblioteca', 'Library')}{#if images.value?.length}{' '}<span class="muted num">{images.value.length}</span>{/if}</h2>
        <Help about={t('Biblioteca', 'Library')} text={t('Intel no permite redistribuirlo, así que se descarga de LVFS o de Intel y se comprueba la huella de cada imagen. También puedes subir un .bin, un .cab o el instalador .exe de Intel.', 'Intel does not allow redistributing it, so it is downloaded from LVFS or from Intel and the fingerprint of each image is checked. You can also upload a .bin, a .cab or Intel’s .exe installer.')} />
      </div>
      <div class="row">
        <a class={['btn small', empty && !cure.length && 'primary']} href="#/downloads"><Icon name="downloads" /> {t('Descargas', 'Downloads')}</a>
        <label class="btn small upload">
          <Icon name="up" />
          {uploading ? t(`Subiendo ${uploading}…`, `Uploading ${uploading}…`) : t('Subir archivo', 'Upload file')}
          <input class="visually-hidden" type="file" accept=".bin,.cab,.exe" multiple disabled={!!uploading} onchange={(e) => upload(e.currentTarget)} />
        </label>
      </div>
    </div>
    {#if empty}<p class="small muted">{t('En la biblioteca no hay ninguna imagen para esta tarjeta', 'The library has no image for this card')}</p>{/if}
    {#if uploadError}<Notice level="danger" title={uploadError} />{/if}
    {#if images.value?.length}
      <details class="lib">
        <summary class="small">{images.value.length === 1 ? t('Ver 1 imagen guardada', 'See 1 saved image') : t(`Ver ${images.value.length} imágenes guardadas`, `See ${images.value.length} saved images`)}</summary>
        <div class="scroll-x">
          <table>
            <thead><tr><th>{t('Pieza', 'Part')}</th><th>{t('Versión', 'Version')}</th><th>{t('Para', 'For')}</th><th>{t('Particiones', 'Partitions')}</th><th>{t('Origen', 'Origin')}</th><th></th></tr></thead>
            <tbody>
              {#each images.value as i (i.sha256)}
                <tr>
                  <td>{componentTech(i.component)}</td>
                  <td><span class="mono">{i.version}</span>{#if i.late}<br /><span class="helped">{@render late()}<Help about={`${componentTech(i.component)} ${i.version}`} text={lateWhy} /></span>{/if}</td>
                  <td>{i.board || i.chip || '–'}{#if !i.known}<br /><Pill tone="warn">{t('Desconocida', 'Unknown')}</Pill>{/if}</td>
                  <td class="num">{i.profile?.vfs ?? ''}{#if i.known && i.profile?.golden}{' '}<Pill tone="accent">Golden</Pill>{/if}</td>
                  <td class="small muted">{i.sources?.[0] ?? i.file}<br />{when(i.addedAt)}</td>
                  <td><button class="btn quiet small" onclick={() => remove(i)} aria-label={t(`Borrar ${componentTech(i.component)} ${imageName(i)}`, `Delete ${componentTech(i.component)} ${imageName(i)}`)}><Icon name="trash" /></button></td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </details>
    {/if}
  </section>
</Page>

<style>
  .held {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 8px;
  }
  .held :global(svg) {
    color: var(--ink-3);
  }
  .requirements {
    background: var(--warning-soft);
  }
  .requirements .what,
  .requirements .what > :global(svg) {
    color: var(--warning-ink);
  }
  .asks {
    display: grid;
    gap: 4px;
  }
  .note {
    max-width: 960px;
  }
  /* A question mark is not the icon of a row. */
  .what :global(.help svg) {
    color: inherit;
  }
  .lines {
    white-space: pre-line;
  }
  /* Four, two and two, or one under the other: never one left on its own. */
  .parts {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 16px;
  }
  @container page (min-width: 900px) {
    .parts {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
  @container page (min-width: 1560px) {
    .parts {
      grid-template-columns: repeat(4, minmax(0, 1fr));
    }
  }
  /* What is open in one does not stretch the others. */
  .parts:has(details[open]) {
    align-items: start;
  }
  article {
    padding-bottom: 0;
  }
  article header {
    display: grid;
    gap: 4px;
    margin-bottom: 16px;
  }
  article > :is(p, .link) {
    margin: 0 0 16px;
  }
  .cand {
    margin: 0 calc(-1 * var(--pad));
    padding: 0 var(--pad);
    border-top: 1px solid var(--line);
  }
  .cand:last-child {
    border-radius: 0 0 11px 11px;
  }
  .cand:has(input:checked) {
    background: var(--accent-soft);
  }
  .cand + :is(p, .link) {
    margin-top: 12px;
  }
  /* The arrow, the choice and the version keep to their columns in every row. */
  .cand summary,
  .line {
    display: grid;
    grid-template-columns: 16px 16px 60px minmax(0, 1fr);
    gap: 0 12px;
    align-items: start;
    padding: 12px 0;
  }
  .line::before {
    content: '';
  }
  .cand summary::before {
    margin: 2px 0;
  }
  .cand .mono {
    line-height: 20px;
  }
  .tags {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px;
    min-height: 20px;
  }
  .tags > :global(span) {
    white-space: normal;
  }
  .cand :is(summary, .line) > .num {
    grid-column: 4;
  }
  .whole {
    white-space: nowrap;
  }
  .inner {
    gap: 12px;
    padding: 4px 0 16px 28px;
  }
  .bar {
    position: sticky;
    bottom: 12px;
    z-index: 2;
    padding: 12px var(--pad);
    border-color: var(--accent);
    box-shadow: var(--shadow-over);
  }
  .upload:focus-within {
    outline: 2px solid var(--accent);
    outline-offset: 2px;
  }
  .lib[open] summary {
    margin-bottom: 12px;
  }
  /* The button that deletes stays in sight when the table does not fit. */
  :is(th, td):last-child {
    position: sticky;
    right: 0;
    width: 1%;
    text-align: right;
  }
  td:last-child {
    background: var(--surface);
  }
  td .btn {
    margin: -6px -13px -6px 0;
  }
  .scroll-x {
    border-radius: 0 0 11px 11px;
  }
  @container page (max-width: 640px) {
    td {
      white-space: nowrap;
    }
    /* Not a border: in a table they do not travel with the cell. */
    :is(th, td):last-child {
      padding-left: 12px;
      box-shadow: inset 1px 0 var(--line);
    }
    td .btn {
      margin-left: -13px;
    }
  }
  /* A finger next to the circle would open the row instead of choosing it. */
  @media (pointer: coarse) {
    .cand input {
      width: 24px;
      height: 24px;
      margin: -2px -4px;
    }
  }
  /* Low, as with a lot of zoom, it would cover the page. */
  @media (max-height: 480px) {
    .bar {
      position: static;
    }
  }
  @media (max-width: 640px) {
    .profile dd {
      font-size: 18px;
      line-height: 24px;
    }
  }
</style>
