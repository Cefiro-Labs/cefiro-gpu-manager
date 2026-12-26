<script lang="ts">
  import { api, errorText, keepToken, post } from '../lib/api'
  import { app, resource } from '../lib/app.svelte'
  import { follow } from '../lib/form.svelte'
  import { when } from '../lib/format'
  import { lang, t, tx } from '../lib/i18n.svelte'
  import { theme } from '../lib/theme.svelte'
  import type { Config, Job, Settings } from '../lib/types'
  import Help from '../ui/Help.svelte'
  import Mark from '../ui/Mark.svelte'
  import Notice from '../ui/Notice.svelte'
  import Page from '../ui/Page.svelte'
  import Pill from '../ui/Pill.svelte'

  type OwnSettings = Pick<Settings, 'polling' | 'alertTempC'>
  const own = (v?: Settings): OwnSettings | undefined => (v ? { polling: v.polling, alertTempC: v.alertTempC } : undefined)
  const audit = resource<Job[]>(() => 'audit')
  const config = resource<Config>(() => 'config')
  let settings = $state<OwnSettings>({ polling: 'adaptive', alertTempC: 90 })
  follow({ topic: () => '', live: () => own(config.value?.settings), form: () => settings, start: (v) => (settings = { ...v }) })
  /** What was saved last here: with anything else in the form, it is not saved. */
  let saved = $state('')
  let unfit = $state(false)
  let error = $state('')
  /** An empty box holds null: it must not pass for a 0, which turns the warning off. */
  const fits = (c: number | null) => Number.isInteger(c) && c! >= 0 && c! <= 120
  async function save() {
    saved = ''
    unfit = !fits(settings.alertTempC)
    if (unfit) return
    const sent: OwnSettings = { polling: settings.polling, alertTempC: settings.alertTempC }
    try {
      await api('PUT', 'config/settings', sent)
      saved = JSON.stringify(sent)
      await config.reload()
    } catch (e) {
      app.fail(e)
    }
  }

  let current = $state('')
  let next = $state('')
  let allAudit = $state(false)
  const shownAudit = $derived(allAudit ? (audit.value ?? []) : (audit.value ?? []).slice(0, 6))
  async function password(e: SubmitEvent) {
    e.preventDefault()
    error = ''
    try {
      await post('password', { current, next })
      keepToken() // it closes every session
      location.reload()
    } catch (x) {
      error = errorText(x)
    }
  }
  function show(j: Job) {
    app.jobs = { ...app.jobs, [j.id]: j }
    app.openJob = j.id
  }
</script>

<Page icon="settings" title={t('Historial y ajustes', 'History and settings')}>
  <section class="panel stack">
    <div class="helped">
      <h2>{t('Cambios hechos', 'Changes made')}</h2>
      <Help about={t('Cambios hechos', 'Changes made')} text={t('Todo lo que Cefiro ha cambiado o descargado. Pulsa uno para ver sus pasos y su registro. Los automáticos son descargas que ha hecho por su cuenta: se eligen en la página Descargas.', 'Everything Cefiro has changed or downloaded. Press one to see its steps and its log. The automatic ones are downloads that it did by itself: they are chosen on the Downloads page.')} />
    </div>
    {#if audit.error}<Notice level="danger" title={audit.error} />{/if}
    {#if audit.value?.length}
      <ul class="log rows">
        {#each shownAudit as j (j.id)}
          <li>
            <Mark level={j.status === 'done' ? 'ok' : 'fail'} label={j.status === 'done' ? t('Hecho', 'Done') : t('No se completó', 'Not completed')} />
            <span class="row"><button class="link" onclick={() => show(j)}>{tx(j.title)}</button>{#if j.auto}<Pill>{t('Automático', 'Automatic')}</Pill>{/if}</span>
            <span class="small muted num">{when(j.started)}</span>
          </li>
        {/each}
      </ul>
      {#if audit.value.length > 6}
        <p class="more-audit"><button class="link small" onclick={() => (allAudit = !allAudit)}>{allAudit ? t('Ver menos', 'Show fewer') : t(`Ver los ${audit.value.length} cambios`, `See all ${audit.value.length} changes`)}</button></p>
      {/if}
    {:else if audit.loading}<p role="status" class="small muted">{t('Cargando historial…', 'Loading history…')}</p>
    {:else if !audit.error}<p class="small muted">{t('Sin cambios todavía', 'No changes yet')}</p>{/if}
  </section>

  <section class="panel stack">
    <div class="helped">
      <h2>{t('Lectura de sensores', 'Sensor readings')}</h2>
      <Help about={t('Lectura de sensores', 'Sensor readings')}>
        <p>{t('Leer los sensores a menudo puede impedir que la tarjeta baje el consumo.', 'Reading the sensors often can keep the card from saving power.')}</p>
        <p><strong>{t('Inteligente', 'Smart')}:</strong> {t('cada segundo o dos si trabaja y la estás mirando. Si no, de vez en cuando.', 'every second or two while it works and you are looking. Otherwise only now and then.')}</p>
        <p><strong>{t('Solo con esta web abierta', 'Only with this page open')}:</strong> {t('sin nadie mirando no se toca la tarjeta.', 'with nobody looking, the card is left alone.')}</p>
        <p><strong>{t('Siempre', 'Always')}:</strong> {t('el historial queda completo.', 'the history is complete.')}</p>
      </Help>
    </div>
    {#if config.error}<Notice level="danger" title={config.error} />{/if}
    <div class="ways" role="radiogroup" aria-label={t('Lectura de sensores', 'Sensor readings')}>
      {#each [['adaptive', t('Inteligente', 'Smart'), t('Lee menos cuando la tarjeta descansa', 'Reads less when the card rests')], ['viewers', t('Solo con esta web abierta', 'Only with this page open'), t('El historial tendrá huecos', 'The history will have gaps')], ['always', t('Siempre', 'Always'), t('La tarjeta puede gastar más en reposo', 'The card may use more power when idle')]] as [v, name, body]}
        <label class="choice"><input type="radio" name="polling" value={v} bind:group={settings.polling} /><span><span class="row"><strong>{name}</strong>{#if v === 'adaptive'}<Pill>{t('Recomendado', 'Recommended')}</Pill>{/if}</span><span class="small muted">{body}</span></span></label>
      {/each}
    </div>
    <div class="row">
      <label for="warn">{t('Avisar si la GPU pasa de', 'Warn if the GPU goes above')}<span class="visually-hidden"> (°C)</span></label>
      <span class="helped"><input id="warn" class="field num temp" type="number" min="0" max="120" bind:value={settings.alertTempC} oninput={() => (unfit = false)} aria-invalid={unfit} aria-describedby={unfit ? 'unfit' : undefined} /> °C
      <Help about={t('Aviso de temperatura', 'Temperature warning')}>
        <p>{t('Sale arriba en cualquier página de Cefiro. Con 0 no hay aviso.', 'It shows at the top of every page of Cefiro. With 0 there is no warning.')}</p>
        <p>{t('Para que además baje la temperatura, elígelo en', 'To have the temperature lowered too, choose it on')} <a href="#/tuning">{t('Rendimiento', 'Performance')}</a>.</p>
      </Help></span>
    </div>
    {#if unfit}<div id="unfit"><Notice level="danger" title={t('Pon un número entero de 0 a 120. Con 0 no hay aviso.', 'Enter a whole number from 0 to 120. With 0 there is no warning.')} /></div>{/if}
    <div class="row foot"><button class="btn primary" disabled={!config.value} onclick={save}>{t('Guardar', 'Save')}</button>{#if saved && saved === JSON.stringify(settings)}<span class="muted small" role="status">{t('Guardado', 'Saved')}</span>{/if}</div>
  </section>

  <div class="pair">
  <section class="panel stack">
    <h2>{t('Aspecto', 'Appearance')}</h2>
    <div class="row looks">
      <label class="stack tight">{t('Idioma', 'Language')}<select class="field" value={lang.value} onchange={(e) => lang.set(e.currentTarget.value as 'es' | 'en')}><option value="es">Español</option><option value="en">English</option></select></label>
      <label class="stack tight">{t('Tema', 'Theme')}<select class="field" value={theme.choice} onchange={(e) => theme.set(e.currentTarget.value as 'auto' | 'light' | 'dark')}><option value="auto">{t('Como el sistema', 'Like the system')}</option><option value="light">{t('Claro', 'Light')}</option><option value="dark">{t('Oscuro', 'Dark')}</option></select></label>
    </div>
  </section>

  {#if !app.session?.simulated}
    <section class="panel stack">
      <h2>{t('Acceso', 'Access')}</h2>
      {#if app.session?.generated}<Notice level="warn" title={t('Sigues con la contraseña del primer arranque', 'You are still using the first-start password')}><p>{t('Está escrita en el registro de Cefiro. Cámbiala.', 'It is written in the Cefiro log. Change it.')}</p></Notice>{/if}
      <form class="stack" onsubmit={password}>
        <label class="stack tight">{t('Contraseña actual', 'Current password')}<input class="field pass" type="password" bind:value={current} autocomplete="current-password" required /></label>
        <label class="stack tight">{t('Contraseña nueva', 'New password')}<input class="field pass" type="password" bind:value={next} autocomplete="new-password" placeholder={t('Mínimo 10 caracteres', 'At least 10 characters')} minlength="10" required /></label>
        {#if error}<Notice level="danger" title={error} />{/if}
        <div class="row"><button class="btn">{t('Cambiar la contraseña', 'Change the password')}</button><button class="btn quiet" type="button" onclick={() => app.logout()}>{t('Cerrar sesión', 'Log out')}</button></div>
      </form>
      <details>
        <summary>Prometheus</summary>
        <p class="small muted inner">{t('Las métricas están en', 'Metrics are at')} <code>/metrics</code>, {t('con esta cabecera:', 'with this header:')} <code>Authorization: Bearer {app.session?.apiToken}</code></p>
      </details>
    </section>
  {/if}
  </div>
</Page>

<style>
  .log li {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr) auto;
    gap: 12px;
  }
  .more-audit {
    padding-top: 12px;
  }
  .rows + .more-audit {
    margin-inline: calc(-1 * var(--pad));
    padding-inline: var(--pad);
    border-top: 1px solid var(--line);
  }
  :global(.panel) > .rows:not(:last-child) {
    margin-bottom: -16px;
  }
  .ways {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 12px 32px;
  }
  @container page (max-width: 1000px) {
    .ways {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  /* What is said once and for all: one beside the other where they fit. */
  .pair {
    display: grid;
    gap: 16px;
    align-items: start;
  }
  @container page (min-width: 900px) {
    .pair:has(> :nth-child(2)) {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
  .choice {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 12px;
    cursor: pointer;
  }
  .choice input {
    margin-top: 2px;
  }
  .choice > span {
    display: grid;
    align-content: start;
    gap: 2px;
  }
  .temp {
    width: 80px;
  }
  .looks {
    gap: 16px;
  }
  .looks .field {
    width: 184px;
  }
  .pass {
    max-width: 360px;
  }
  .inner {
    margin-top: 8px;
    padding-left: 28px;
  }
  @media (max-width: 640px) {
    .looks label {
      flex: 1 1 184px;
    }
    .looks .field {
      width: 100%;
    }
    .log li {
      grid-template-columns: 16px minmax(0, 1fr);
      gap: 0 12px;
    }
    .log li > :last-child {
      grid-column: 2;
    }
  }
</style>
