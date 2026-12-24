<script lang="ts">
  import { errorText, keepToken, post } from '../lib/api'
  import { app } from '../lib/app.svelte'
  import { t } from '../lib/i18n.svelte'
  import Fins from '../ui/Fins.svelte'
  import Logo from '../ui/Logo.svelte'
  import Notice from '../ui/Notice.svelte'

  let password = $state('')
  let error = $state('')
  let busy = $state(false)

  async function submit(e: SubmitEvent) {
    e.preventDefault()
    busy = true
    error = ''
    try {
      keepToken((await post<{ token: string }>('login', { password })).token)
      await app.start()
    } catch (x) {
      error = errorText(x)
    } finally {
      busy = false
    }
  }
</script>

<svelte:head><title>{t('Entrar', 'Log in')} · Cefiro GPU Manager</title></svelte:head>
<header><Logo size={36} /></header>
<main>
  <div class="band"><Fins /></div>
  <form class="stack" onsubmit={submit}>
    <div class="titled">
      <p class="section-tag">{t('Acceso', 'Access')}</p>
      <h1>{t('Entra para gestionar tu tarjeta', 'Log in to manage your card')}</h1>
      <p class="lead">{t('Firmware, particiones, arranque y monitor para Intel Arc Pro', 'Firmware, partitions, boot and monitoring for Intel Arc Pro')}</p>
    </div>
    <label class="stack tight">
      <strong>{t('Contraseña', 'Password')}</strong>
      <!-- svelte-ignore a11y_autofocus -->
      <input class="field" type="password" bind:value={password} autocomplete="current-password" required autofocus />
    </label>
    {#if error}<Notice level="danger" title={error} />{/if}
    <button class="btn primary" disabled={busy}>{t('Entrar', 'Log in')}</button>
    <div class="help small muted">
      <p>{t('La primera contraseña está en el registro de Cefiro:', 'The first password is in the Cefiro log:')}</p>
      <ul>
        <li>{t('Con Docker:', 'With Docker:')} <code>docker logs cefiro-gpu-manager</code></li>
        <li>{t('Como servicio del sistema:', 'As a system service:')} <code>journalctl -u cefiro-gpu-manager</code></li>
        <li>{t('En TrueNAS o Unraid: el registro del contenedor, en su web', 'On TrueNAS or Unraid: the container log, on its web page')}</li>
      </ul>
    </div>
  </form>
</main>

<style>
  header {
    display: flex;
    align-items: center;
    height: 68px;
    padding: 0 32px;
    border-bottom: 1px solid var(--line);
    background: var(--surface);
  }
  main {
    position: relative;
    isolation: isolate;
    display: grid;
    place-items: center;
    min-height: calc(100dvh - 68px);
    padding: 32px 16px 64px;
    overflow: hidden;
    background: var(--canvas);
  }
  .band {
    position: absolute;
    z-index: -1;
    inset: auto 0 0;
    height: 160px;
  }
  form {
    width: min(424px, 100%);
    gap: 24px;
  }
  .titled {
    gap: 8px;
  }
  h1 {
    letter-spacing: -0.8px;
  }
  .field,
  .btn {
    min-height: 46px;
  }
  .help {
    padding-top: 20px;
    border-top: 1px solid var(--line);
  }
  ul {
    display: grid;
    gap: 4px;
    margin-top: 8px;
  }
  code {
    white-space: nowrap;
  }
  @media (max-width: 640px) {
    header {
      padding: 0 16px;
    }
    main {
      place-items: start center;
    }
  }
</style>
