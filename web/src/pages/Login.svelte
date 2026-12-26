<script lang="ts">
  import { ApiError, errorText, keepToken, post } from '../lib/api'
  import { app } from '../lib/app.svelte'
  import { t } from '../lib/i18n.svelte'
  import Fins from '../ui/Fins.svelte'
  import Logo from '../ui/Logo.svelte'
  import Notice from '../ui/Notice.svelte'

  let password = $state('')
  let error = $state('')
  let busy = $state(false)
  let wait = $state(0)

  $effect(() => {
    if (wait <= 0) return
    const timer = setInterval(() => {
      wait = Math.max(0, wait - 1)
    }, 1000)
    return () => clearInterval(timer)
  })

  async function submit(e: SubmitEvent) {
    e.preventDefault()
    if (busy || wait > 0) return
    busy = true
    error = ''
    app.error = ''
    try {
      keepToken((await post<{ token: string }>('login', { password })).token)
      await app.start()
      if (!app.session?.authenticated && app.error) error = app.error
    } catch (x) {
      error = errorText(x)
      if (x instanceof ApiError && x.status === 429 && x.retryAfter > 0) wait = Math.ceil(x.retryAfter)
    } finally {
      busy = false
    }
  }
</script>

<svelte:head><title>{t('Entrar', 'Log in')} · Cefiro GPU Manager</title></svelte:head>
<header><Logo size={36} /></header>
<main>
  <div class="band"><Fins /></div>
  <form class="stack panel" onsubmit={submit}>
    <h1>{t('Iniciar sesión', 'Log in')}</h1>
    <label class="stack tight">
      <strong>{t('Contraseña', 'Password')}</strong>
      <!-- svelte-ignore a11y_autofocus -->
      <input class="field" type="password" bind:value={password} autocomplete="current-password" required autofocus />
    </label>
    {#if error}<Notice level="danger" title={error} />{/if}
    <button class="btn primary" disabled={busy || wait > 0}>{wait > 0 ? t(`Espera ${wait} s`, `Wait ${wait} s`) : t('Entrar', 'Log in')}</button>
    <details class="help small muted">
      <summary>{t('¿Dónde está la primera contraseña?', 'Where is the first password?')}</summary>
      <ul>
        <li>{t('Docker:', 'Docker:')} <code>docker logs cefiro-gpu-manager</code></li>
        <li>{t('Servicio:', 'Service:')} <code>journalctl -u cefiro-gpu-manager</code></li>
        <li>{t('TrueNAS / Unraid: registro del contenedor en su web', 'TrueNAS / Unraid: container log on its web page')}</li>
      </ul>
    </details>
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
    grid-template-columns: minmax(0, 1fr);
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
    width: min(456px, 100%);
    padding: clamp(18px, 5vw, 32px);
    gap: 24px;
  }
  .field,
  .btn {
    min-height: 46px;
  }
  .help {
    padding-top: 16px;
    border-top: 1px solid var(--line);
  }
  ul {
    display: grid;
    gap: 4px;
    margin-top: 8px;
    padding-left: 28px;
  }
  code {
    overflow-wrap: anywhere;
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
