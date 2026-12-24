<script lang="ts">
  import type { Snippet } from 'svelte'
  import { app, resource } from '../lib/app.svelte'
  import { follow } from '../lib/form.svelte'
  import { num } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { Control, FanPoint, Goal, Range, TuningConfig, TuningState } from '../lib/types'
  import FanCurve from '../ui/FanCurve.svelte'
  import Help from '../ui/Help.svelte'
  import Needs from '../ui/Needs.svelte'
  import Notice from '../ui/Notice.svelte'
  import Page from '../ui/Page.svelte'
  import Pill from '../ui/Pill.svelte'
  import Slider from '../ui/Slider.svelte'

  const bdf = $derived(app.gpu?.bdf)
  const res = resource<TuningState>(() => (bdf ? `gpus/${bdf}/tuning` : null))
  const s = $derived(res.value)
  const goals = $derived(s?.guide?.goals ?? [])
  /** What a goal does and costs, in a few words. The figures behind it go in its help. */
  function brief(g: Goal) {
    if (g.id === 'temp') return t(`Cefiro baja el consumo, y con él la velocidad, solo cuando se calienta${s?.powerCap.min ? `: hasta ${s.powerCap.min} W si hace falta` : ''}`, `Cefiro lowers the power, and the speed with it, only when it gets hot${s?.powerCap.min ? `: down to ${s.powerCap.min} W if needed` : ''}`)
    if (g.config.powerCap) return t(`Límite de ${g.config.powerCap} W, que puede costar velocidad`, `A limit of ${g.config.powerCap} W, which may cost speed`)
    return ''
  }
  const needs = (c: Control) => s?.guide?.needs[c] ?? []

  const stock: FanPoint[] = [
    { tempC: 45, percent: 20 },
    { tempC: 60, percent: 40 },
    { tempC: 75, percent: 65 },
    { tempC: 88, percent: 90 },
    { tempC: 94, percent: 100 },
  ]
  const values = (x: TuningState) => ({
    holdOn: x.hold.value > 0,
    holdAt: x.hold.value || x.hold.advised,
    clockMin: x.clockMin.value,
    clockMax: x.clockMax.value,
    powerCap: x.powerCap.value,
    tempLimit: x.tempLimit.value,
    profile: x.powerProfile.value,
    fanMode: x.fan.mode || 'auto',
    curve: x.fan.points?.length ? x.fan.points : stock,
  })
  type Values = ReturnType<typeof values>
  let v = $state<Values>({ holdOn: false, holdAt: 0, clockMin: 0, clockMax: 0, powerCap: 0, tempLimit: 0, profile: '', fanMode: 'auto', curve: [] })
  /** The person wants to choose the values, although they may be those of a goal. */
  let own = $state(false)
  function start() {
    if (!s) return
    v = structuredClone(values(s))
    own = false
  }
  /** What counts: something that was moved and is no longer on screen is not an edit. */
  const counts = (x: Values) => ({ ...x, holdAt: x.holdOn ? x.holdAt : 0, curve: x.fanMode === 'manual' ? x.curve : [] })
  const discard = follow({ topic: () => `${bdf} ${app.applied('tuning.apply', bdf)}`, live: () => s && counts(values(s)), form: () => counts(v), start })

  /** What to ask for: only what is not the factory value. */
  function config(s: TuningState, v: Values): TuningConfig {
    // Another program may have left a value that is not whole, or out of range.
    const pick = (r: Range, n: number) => (r.supported && n !== r.default ? Math.min(r.max, Math.max(r.min, Math.round(n))) : undefined)
    return {
      holdTemp: s.hold.supported && v.holdOn ? v.holdAt : undefined,
      clockMin: pick(s.clockMin, v.clockMin),
      clockMax: pick(s.clockMax, v.clockMax),
      powerCap: pick(s.powerCap, v.powerCap),
      tempLimit: pick(s.tempLimit, v.tempLimit),
      powerProfile: s.powerProfile.supported && v.profile !== 'base' ? v.profile : undefined,
      fanMode: s.fan.supported && v.fanMode !== 'auto' ? v.fanMode : undefined,
      fanCurve: s.fan.supported && v.fanMode === 'manual' ? ($state.snapshot(v.curve) as FanPoint[]) : undefined,
    }
  }
  const wanted = $derived(s ? config(s, v) : {})
  const key = (c: TuningConfig) => JSON.stringify([c.holdTemp, c.clockMin, c.clockMax, c.powerCap, c.tempLimit, c.powerProfile, c.fanMode, c.fanCurve])
  const goalOf = (c: TuningConfig) => goals.find((g) => key(g.config) === key(c))?.id ?? 'own'
  const goal = $derived(own ? 'own' : goalOf(wanted))
  /** What is in force. */
  const current = $derived(s ? config(s, values(s)) : {})
  const inForce = $derived(s ? goalOf(current) : '')
  /** The form for a configuration: what it does not say is at its factory value. */
  const filled = (s: TuningState, c: TuningConfig): Values => ({
    holdOn: c.holdTemp !== undefined,
    holdAt: c.holdTemp ?? s.hold.advised,
    clockMin: c.clockMin ?? s.clockMin.default,
    clockMax: c.clockMax ?? s.clockMax.default,
    powerCap: c.powerCap ?? s.powerCap.default,
    tempLimit: c.tempLimit ?? s.tempLimit.default,
    profile: c.powerProfile ?? (s.powerProfile.supported ? 'base' : ''),
    fanMode: c.fanMode ?? 'auto',
    curve: c.fanCurve ?? v.curve,
  })
  function choose(c: TuningConfig) {
    if (!s) return
    v = filled(s, c)
    own = false
  }
  /** What is saved, without what cannot be adjusted now. */
  const again = $derived(s?.desired ? config(s, filled(s, s.desired)) : {})
  /** Something saved is neither in force nor in what would be applied. */
  const lost = $derived.by(() => {
    if (!s?.desired || !s.drift?.length) return false
    const is = (c: TuningConfig, k: string) => JSON.stringify(c[k as keyof TuningConfig])
    return Object.keys(s.desired).some((k) => s.desired && ![current, wanted].some((c) => is(c, k) === is(s.desired!, k)))
  })

  const profiles = $derived<Record<string, string>>({ base: t('Normal', 'Normal'), power_saving: t('Ahorro', 'Saving') })
  const fanModes = $derived<Record<string, string>>({ auto: t('Automático', 'Automatic'), manual: t('Mi curva', 'My curve'), full: t('Siempre al máximo', 'Always at maximum') })
  /** What differs from what is in force, in words. */
  const changes = $derived.by(() => {
    if (!s) return []
    const a = values(s)
    const out: { what: string; from: string; to: string }[] = []
    const add = (what: string, from: string, to: string) => from !== to && out.push({ what, from, to })
    const held = (x: Values) => (x.holdOn ? `${x.holdAt} °C` : t('sin vigilar', 'not watched'))
    if (s.hold.supported) add(t('Temperatura que no debe pasar', 'Temperature to stay under'), held(a), held(v))
    if (s.tempLimit.supported) add(t('Límite de la propia tarjeta', "The card's own limit"), `${a.tempLimit} °C`, `${v.tempLimit} °C`)
    if (s.powerCap.supported) add(t('Consumo máximo', 'Maximum power'), `${a.powerCap} W`, `${v.powerCap} W`)
    if (s.fan.supported) {
      add(t('Ventilador', 'Fan'), fanModes[a.fanMode] ?? a.fanMode, fanModes[v.fanMode] ?? v.fanMode)
      if (a.fanMode === 'manual' && v.fanMode === 'manual' && JSON.stringify(a.curve) !== JSON.stringify(v.curve)) add(t('Curva del ventilador', 'Fan curve'), t('la de ahora', 'the current one'), t('la que has dibujado', 'the one you drew'))
    }
    if (s.clockMax.supported) add(t('Frecuencia máxima', 'Maximum clock'), `${a.clockMax} MHz`, `${v.clockMax} MHz`)
    if (s.clockMin.supported) add(t('Frecuencia mínima', 'Minimum clock'), `${a.clockMin} MHz`, `${v.clockMin} MHz`)
    if (s.powerProfile.supported) add(t('Perfil de energía', 'Power profile'), profiles[a.profile] ?? a.profile, profiles[v.profile] ?? v.profile)
    return out
  })
  const crossed = $derived(!!s?.clockMin.supported && v.clockMin > v.clockMax)
  const propose = (tuning: TuningConfig) => bdf && app.propose({ kind: 'tuning.apply', gpu: bdf, tuning })

  const sample = $derived(app.sample)
  const temps = $derived(Object.fromEntries((sample?.temps ?? []).map((x) => [x.key, x])))
  const gpuTemp = $derived(temps.pkg?.c)
  /** What Cefiro is doing at this moment to hold the temperature. */
  const holding = $derived.by(() => {
    const cap = sample?.power.cap
    if (!s?.hold.value || s.hold.failing || sample?.mode !== 'live' || cap == null || gpuTemp === undefined || temps.pkg?.stale) return ''
    const above = gpuTemp > s.hold.value + 3
    if (above && cap <= s.powerCap.min + 1)
      return t(`El consumo ya está al mínimo, ${num(cap)} W, y aun así pasa de ${s.hold.value} °C. Mejora la ventilación o elige más grados.`, `Power is already at the minimum, ${num(cap)} W, and it is still above ${s.hold.value} °C. Improve the airflow or choose a higher temperature.`)
    if (cap >= s.powerCap.value - 0.5)
      return above ? t(`Está por encima de ${s.hold.value} °C y el consumo todavía no ha bajado.`, `It is above ${s.hold.value} °C and the power has not come down yet.`) : t('Ahora no hace falta bajar nada.', 'Nothing has to be lowered right now.')
    if (above) return t(`Está bajando el consumo, ahora hasta ${num(cap)} W, para volver a ${s.hold.value} °C. Puede tardar unos minutos.`, `It is lowering the power, to ${num(cap)} W so far, to get back to ${s.hold.value} °C. It may take a few minutes.`)
    return t(`Ahora mismo limita el consumo a ${num(cap)} W para no pasar de ${s.hold.value} °C.`, `Right now it limits power to ${num(cap)} W to stay under ${s.hold.value} °C.`)
  })

  const fanHelp = $derived.by(() => {
    if (!s) return ''
    if (s.fan.supported) return [tx(s.fan.reason), s.fan.guard && t('Aunque la curva diga otra cosa, la tarjeta pone el ventilador al máximo cerca de su límite de temperatura.', 'Whatever the curve says, the card runs the fan at maximum near its temperature limit.')].filter(Boolean).join('\n')
    if (s.powerCap.supported) return t('Si lo que quieres es menos calor o menos ruido, limita la temperatura o el consumo.', 'If what you want is less heat or less noise, limit the temperature or the power.')
    return s.clockMax.supported ? t('Si lo que quieres es menos calor o menos ruido, baja la frecuencia máxima.', 'If what you want is less heat or less noise, lower the maximum clock.') : ''
  })

  const service = $derived(app.state?.boot.service)
  /** Whether what is saved, or is about to be, has something that the card forgets. */
  const forgotten = $derived(Object.entries(changes.length ? wanted : (s?.desired ?? {})).some(([k, x]) => k !== 'holdTemp' && x !== undefined))
</script>

{#snippet pill(c: Control)}
  {const all = $derived(needs(c).map((n) => n.status))}
  {#if all.includes('missing')}<Pill tone="warn">{t('Falta algo', 'Something is missing')}</Pill>
  {:else if all.includes('warn')}<Pill tone="warn">{t('Con un aviso', 'With a warning')}</Pill>
  {:else if all.includes('unknown')}<Pill>{t('Por comprobar', 'To be checked')}</Pill>
  {:else if all.length}<Pill>{t('Listo', 'Ready')}</Pill>{/if}
{/snippet}

{#snippet head(name: string, c: Control, now: Snippet, help: string)}
  <header>
    <div class="helped"><h3>{name}</h3>{#if help}<Help about={name} text={help} />{/if}</div>
    <p class="small muted num">{@render now()}</p>
    {@render pill(c)}
  </header>
{/snippet}

<Page
  icon="tuning"
  title={t('Rendimiento', 'Performance')}
  help={t('Elige qué quieres de la tarjeta o ajústala a mano. Si a algo le falta un requisito, aquí pone cuál es y cómo conseguirlo.', 'Choose what you want from the card, or adjust it by hand. If something lacks a requirement, it says here which one and how to get it.')}
>
  {#if res.error}<Notice level="danger" title={res.error} />{/if}
  {#if s && !s.available}
    <Notice level="warn" title={t('Ahora no se puede ajustar', 'It cannot be adjusted right now')}><p>{tx(s.reason)}</p></Notice>
    {#if needs('card').length}<section class="panel stack"><h2>{t('Qué hace falta', 'What it takes')}</h2><Needs needs={needs('card')} /></section>{/if}
  {:else if s}
    {#if s.drift?.length}
      <Notice level="warn" title={key(current) === key(s.desired ?? {}) ? t('Cefiro no puede mantener lo que guardaste', 'Cefiro cannot keep what you saved') : t('Los valores actuales no son los que guardaste', 'The current values are not the ones you saved')}>
        <ul>{#each s.drift as d}<li>{tx(d)}</li>{/each}</ul>
        {#if key(again) !== key({}) && key(again) !== key(current) && !changes.length}
          {#if key(again) !== key(s.desired ?? {})}<p>{t('Al volver a aplicarlo se olvida lo que ahora no se puede ajustar.', 'Applying them again forgets what cannot be adjusted now.')}</p>{/if}
          <div><button class="btn small" disabled={app.planning} onclick={() => propose(again)}>{t('Volver a aplicar lo guardado', 'Apply the saved ones again')}</button></div>
        {/if}
      </Notice>
    {/if}

    <section class="panel stack">
      <div class="helped">
        <h2><span class="step">1</span>{t('¿Qué quieres conseguir?', 'What do you want?')}</h2>
        <Help about={t('¿Qué quieres conseguir?', 'What do you want?')} text={t('Si no sabes cuál, deja la que está puesta. Nada cambia hasta el paso 3, y siempre puedes volver a los valores de fábrica.', 'If you are not sure, leave the one in use. Nothing changes until step 3, and you can always go back to the factory values.')} />
      </div>
      <!-- A row for each: the choice, its name, and what it does. -->
      <div class="goals rows" role="radiogroup" aria-label={t('Objetivo', 'Goal')}>
        {#each goals as g (g.id)}
          <div class={['goal', goal === g.id && 'on']}>
            <div class="helped">
              <label>
                <input type="radio" name="goal" value={g.id} checked={goal === g.id} onchange={() => choose(g.config)} aria-describedby="goal-{g.id}" />
                <span class="row"><strong>{tx(g.title)}</strong>{#if inForce === g.id}<Pill tone="accent">{t('Ahora', 'Now')}</Pill>{/if}</span>
              </label>
              {#if brief(g)}<Help about={tx(g.title)} text={tx(g.text)} />{/if}
            </div>
            <span class="muted" id="goal-{g.id}">{brief(g) || tx(g.text)}</span>
          </div>
        {/each}
        <div class={['goal', goal === 'own' && 'on']}>
          <label>
            <input type="radio" name="goal" value="own" checked={goal === 'own'} onchange={() => (own = true)} aria-describedby="goal-own" />
            <span class="row"><strong>{t('Elegir yo los valores', 'Choose the values myself')}</strong>{#if inForce === 'own'}<Pill tone="accent">{t('Ahora', 'Now')}</Pill>{/if}</span>
          </label>
          <span class="muted" id="goal-own">{t('Mueve lo que quieras en el paso 2', 'Move whatever you like in step 2')}</span>
        </div>
      </div>
    </section>

    <section class="panel stack">
      <div class="row between">
        <h2><span class="step">2</span>{t('Ajustes', 'Settings')}</h2>
        <button class="btn small" disabled={res.loading} onclick={() => res.reload()}>{t('Comprobar otra vez', 'Check again')}</button>
      </div>

      <div class="controls">
      <div class="control">
        {#snippet nowTemp()}
          {t('Ahora:', 'Now:')}
          {#if gpuTemp}{t(`GPU a ${num(gpuTemp)} °C`, `GPU at ${num(gpuTemp)} °C`)}{#if temps.pkg?.stale}{' '}{t('(lectura antigua)', '(old reading)')}{/if}{#if temps.vram}, {t(`memoria a ${num(temps.vram.c)} °C`, `memory at ${num(temps.vram.c)} °C`)}{/if}{:else}{t('sin lectura', 'no reading')}{/if}
        {/snippet}
        {@render head(t('Temperatura', 'Temperature'), 'hold', nowTemp, s.hold.supported ? tx(s.hold.reason) : '')}
        <div class="stack">
        {#if s.hold.supported}
          <label class="row check"><input type="checkbox" bind:checked={v.holdOn} /> <strong>{t('Que Cefiro no deje que la GPU pase de una temperatura', 'Have Cefiro keep the GPU under a temperature')}</strong></label>
          {#if v.holdOn}<Slider label={t('No pasar de', 'Stay under')} unit="°C" range={s.hold} bind:value={v.holdAt} />{/if}
          {#if holding}<p class="small">{holding}</p>{/if}
        {:else}<Needs needs={needs('hold')} />{/if}
        <details class="own">
          <summary><strong>{t('El límite de la propia tarjeta', "The card's own limit")}</strong> {@render pill('temp')}</summary>
          <div class="stack">
            <p class="small muted">{t('La temperatura a la que la tarjeta se frena sola. Para lo de arriba no hace falta.', 'The temperature at which the card slows down by itself. The option above does not need it.')}</p>
            {#if s.tempLimit.supported}
              <Slider label={t('Temperatura a la que se frena', 'Temperature at which it slows down')} unit="°C" range={s.tempLimit} help={tx(s.tempLimit.reason)} bind:value={v.tempLimit} />
            {:else}<Needs needs={needs('temp')} />{/if}
          </div>
        </details>
        </div>
      </div>

      <div class="control">
        {#snippet nowPower()}{t('Ahora:', 'Now:')} {sample?.power.card != null ? `${num(sample.power.card)} W` : t('sin lectura', 'no reading')}{/snippet}
        {@render head(t('Consumo', 'Power'), 'power', nowPower, s.powerCap.supported ? tx(s.powerCap.reason) : '')}
        <div class="stack">
        {#if s.powerCap.supported}
          <Slider label={t('Consumo máximo', 'Maximum power')} unit="W" range={s.powerCap} bind:value={v.powerCap} />
        {/if}
        {#if needs('power').some((n) => n.status !== 'ok')}<Needs needs={needs('power')} />{/if}
        </div>
      </div>

      <div class="control">
        {#snippet nowFan()}{t('Ahora:', 'Now:')} {sample?.fans?.length ? sample.fans.map((f) => `${num(f.rpm)} rpm`).join(', ') : t('sin lectura', 'no reading')}{/snippet}
        {@render head(t('Ventilador', 'Fan'), 'fan', nowFan, fanHelp)}
        <div class="stack">
        {#if s.fan.supported}
          <div class="row fan" role="radiogroup" aria-label={t('Control del ventilador', 'Fan control')}>
            {#each Object.entries(fanModes) as [mode, name] (mode)}
              <label class="row"><input type="radio" name="fan" value={mode} bind:group={v.fanMode} /> {name}</label>
            {/each}
          </div>
          {#if v.fanMode === 'manual'}
            <FanCurve bind:points={v.curve} now={gpuTemp} />
            <p class="small muted">{t('Arrastra los puntos, o usa las flechas del teclado', 'Drag the points, or use the arrow keys')}</p>
          {/if}
        {:else}
          <p>{t('De momento decide la propia tarjeta', 'For now the card itself decides')}</p>
          <Needs needs={needs('fan')} />
        {/if}
        </div>
      </div>

      <div class="control">
        {#snippet nowClock()}{t('Ahora:', 'Now:')} {sample?.gts?.[0] && sample.mode !== 'asleep' && sample.mode !== 'off' ? `${num(sample.gts[0].actMhz)} MHz` : t('sin lectura', 'no reading')}{/snippet}
        {@render head(t('Frecuencia', 'Clock'), 'clock', nowClock, s.clockMax.supported ? tx(s.clockMax.reason) : '')}
        <div class="stack">
        {#if s.clockMax.supported}
          <Slider label={t('Máxima', 'Maximum')} unit="MHz" range={s.clockMax} bind:value={v.clockMax} />
          <details class="own">
            <summary><strong>{t('Ajustes finos', 'Fine tuning')}</strong></summary>
            <div class="stack">
              <Slider label={t('Mínima', 'Minimum')} unit="MHz" range={s.clockMin} help={tx(s.clockMin.reason)} bind:value={v.clockMin} />
              {#if v.clockMin < s.clockMin.default}<p class="small">{t(`Si notas cuelgues, vuelve a ${s.clockMin.default} MHz`, `If you see hangs, go back to ${s.clockMin.default} MHz`)}</p>{/if}
              {#if s.powerProfile.supported}
                <label class="stack tight">
                  <strong>{t('Perfil de energía', 'Power profile')}</strong>
                  <select class="field short" bind:value={v.profile} aria-describedby={v.profile === 'power_saving' ? 'saving' : undefined}>
                    <option value="base">{profiles.base}</option>
                    <option value="power_saving">{profiles.power_saving}</option>
                  </select>
                </label>
                {#if v.profile === 'power_saving'}<p class="small muted" id="saving">{t('Sube la frecuencia con más calma', 'It raises the clock more slowly')}</p>{/if}
              {:else}
                <strong>{t('Perfil de energía', 'Power profile')}</strong>
                <Needs needs={needs('profile')} />
              {/if}
            </div>
          </details>
        {:else}<Needs needs={needs('clock')} />{/if}
        {#if crossed}<Notice level="danger" title={t(`La mínima, ahora en ${v.clockMin} MHz, no puede superar a la máxima`, `The minimum, now at ${v.clockMin} MHz, cannot be above the maximum`)}><p>{t('Se cambia en «Ajustes finos».', 'It is changed under "Fine tuning".')}</p></Notice>{/if}
        </div>
      </div>
      </div>
    </section>

    <section class="panel stack">
      <h2><span class="step">3</span>{t('Revisar y aplicar', 'Review and apply')}</h2>
      {#if changes.length}
        <ul class="changes num">{#each changes as c (c.what)}<li><span class="muted">{c.what}</span> <span><span class="from">{c.from}</span> <span aria-label={t('pasa a', 'becomes')}>→</span> <strong>{c.to}</strong></span></li>{/each}</ul>
        {#if lost}<p>{t('Al aplicar esto se olvida lo que guardaste y ahora no está puesto.', 'Applying this forgets what you saved and is not in force now.')}</p>{/if}
      {:else}<p class="muted">{t('Todavía no has cambiado nada', 'You have not changed anything yet')}</p>{/if}
      {#if v.holdOn || forgotten}
        <div class="lasts stack tight">
          <h3>{t('Para que dure', 'To make it last')}</h3>
          {#if v.holdOn}<p>{t('Cefiro solo vigila la temperatura mientras esté en marcha', 'Cefiro only watches the temperature while it is running')}</p>{/if}
          {#if forgotten && service?.installed && service.enabled && service.failed}
            <p>{t('El servicio de arranque, que repite los ajustes de la tarjeta, falló en el último arranque.', 'The boot service, which repeats the settings of the card, failed at the last boot.')} <a href="#/boot">{t('Ver en Arranque', 'See it on Boot')}</a></p>
          {:else if forgotten && service?.installed && service.enabled}
            <p>{t('El servicio de arranque repite los ajustes de la tarjeta al encender el equipo', 'The boot service repeats the settings of the card when the machine turns on')}</p>
          {:else if forgotten}
            <p>{t('La tarjeta olvida sus ajustes al reiniciar. Falta el servicio de arranque, que los repite solo.', 'The card forgets its settings on reboot. The boot service, which repeats them by itself, is missing.')}</p>
            <div><button class="btn small" disabled={app.planning} onclick={() => app.propose({ kind: 'boot.service', install: true })}>{t('Instalar el servicio de arranque', 'Install the boot service')}</button></div>
          {/if}
        </div>
      {/if}
      <div class="row foot">
        <button class="btn primary" disabled={app.planning || crossed || !changes.length} onclick={() => propose(wanted)}>{t('Revisar y aplicar', 'Review and apply')}</button>
        {#if changes.length}<button class="btn" onclick={discard}>{t('Descartar cambios', 'Discard changes')}</button>{/if}
        {#if inForce !== 'full' || s.desired}<button class="btn quiet" disabled={app.planning} onclick={() => propose({})}>{t('Volver a los valores de fábrica', 'Back to factory values')}</button>{/if}
      </div>
    </section>
  {/if}
</Page>

<style>
  .step {
    display: inline-grid;
    place-items: center;
    width: 24px;
    height: 24px;
    margin-right: 12px;
    border-radius: 7px;
    background: var(--accent-soft);
    color: var(--accent);
    font-size: 13px;
    letter-spacing: 0;
  }
  .goal {
    position: relative;
    display: grid;
    grid-template-columns: 324px minmax(0, 1fr);
    gap: 0 12px;
    align-items: start;
    transition: background-color 150ms var(--ease);
  }
  .goal:hover {
    background: var(--hover);
  }
  .goal.on {
    background: var(--accent-soft);
  }
  .goal:last-child {
    border-radius: 0 0 11px 11px;
  }
  .goal label {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 12px;
    align-items: start;
    cursor: pointer;
  }
  /* The whole row chooses, except for its help. */
  .goal label::after {
    content: '';
    position: absolute;
    inset: 0;
  }
  .goal input,
  .goal :global(.help) {
    position: relative;
    z-index: 1;
  }
  .control {
    display: grid;
    grid-template-columns: 232px minmax(0, 1fr);
    gap: 16px 32px;
    margin: 0 calc(-1 * var(--pad));
    padding: 20px var(--pad);
    border-top: 1px solid var(--line);
  }
  .controls {
    margin: 4px 0 calc(-1 * var(--pad));
  }
  /* With room for it, two and two: each with its name above. */
  @container page (min-width: 1280px) {
    .controls {
      display: grid;
      grid-template-columns: repeat(2, minmax(0, 1fr));
      margin: 4px calc(-1 * var(--pad)) calc(-1 * var(--pad));
    }
    .control {
      grid-template-columns: minmax(0, 1fr);
      align-content: start;
      margin: 0;
    }
    .control:nth-child(even) {
      border-left: 1px solid var(--line);
    }
    .control header {
      grid-template-columns: auto minmax(0, 1fr) auto;
      align-items: baseline;
      gap: 12px;
      justify-items: stretch;
    }
  }
  .control header {
    display: grid;
    gap: 4px;
    align-content: start;
    justify-items: start;
  }
  .fan {
    gap: 8px 24px;
  }
  @media (pointer: coarse) {
    .fan label {
      min-height: 32px;
    }
  }
  .check {
    flex-wrap: nowrap;
    align-items: start;
    gap: 12px;
  }
  .own > .stack {
    padding: 16px 0 0 28px;
  }
  .changes {
    display: grid;
    gap: 8px;
  }
  .changes li {
    display: grid;
    grid-template-columns: 272px minmax(0, 1fr);
    gap: 0 12px;
  }
  .from {
    color: var(--ink-3);
  }
  .lasts {
    padding-top: 16px;
    border-top: 1px solid var(--line);
  }
  .lasts p {
    max-width: 78ch;
  }
  .short {
    max-width: 416px;
  }
  @container page (max-width: 760px) {
    .goal {
      grid-template-columns: minmax(0, 1fr);
      gap: 4px;
    }
    .goal > :last-child {
      margin-left: 28px;
      font-size: 13px;
      line-height: 20px;
    }
    .control {
      grid-template-columns: minmax(0, 1fr);
    }
    .control header {
      grid-template-columns: minmax(0, 1fr) auto;
      align-items: center;
    }
    .control header p {
      grid-area: 2 / 1;
    }
    .changes li {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
