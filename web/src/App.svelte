<script lang="ts">
  import { untrack } from 'svelte'
  import { MediaQuery } from 'svelte/reactivity'
  import { app, type Page } from './lib/app.svelte'
  import { num, pageName } from './lib/format'
  import { lang, t, tx } from './lib/i18n.svelte'
  import { cardModel, memorySplit } from './lib/vf'
  import { theme } from './lib/theme.svelte'
  import Boot from './pages/Boot.svelte'
  import Doctor from './pages/Doctor.svelte'
  import Downloads from './pages/Downloads.svelte'
  import Firmware from './pages/Firmware.svelte'
  import Login from './pages/Login.svelte'
  import Monitor from './pages/Monitor.svelte'
  import Overview from './pages/Overview.svelte'
  import Partitions from './pages/Partitions.svelte'
  import Settings from './pages/Settings.svelte'
  import Tuning from './pages/Tuning.svelte'
  import Icon from './ui/Icon.svelte'
  import JobDialog from './ui/JobDialog.svelte'
  import Logo from './ui/Logo.svelte'
  import Notice from './ui/Notice.svelte'
  import Pill from './ui/Pill.svelte'
  import PlanDialog from './ui/PlanDialog.svelte'

  const views = { overview: Overview, monitor: Monitor, partitions: Partitions, firmware: Firmware, boot: Boot, tuning: Tuning, downloads: Downloads, doctor: Doctor, settings: Settings }
  const nav = $derived<{ name: string; items: Page[] }[]>([
    { name: t('Tarjeta', 'Card'), items: ['overview', 'monitor'] },
    { name: t('Configurar', 'Configure'), items: ['partitions', 'firmware', 'boot', 'tuning'] },
    { name: t('Equipo', 'Machine'), items: ['downloads', 'doctor', 'settings'] },
  ])
  let open = $state(false)
  const narrow = new MediaQuery('max-width: 860px')
  /** The menu covers the page. Never only "open": it stays so if the window grows. */
  const menu = $derived(open && narrow.current)
  let content = $state<HTMLElement>()
  let burger = $state<HTMLButtonElement>()
  let strip = $state<HTMLElement>()
  let head = $state(0)
  let said = $state(0)
  // What takes the focus is not left under the notices that stay on screen: see app.css.
  $effect(() => document.documentElement.style.setProperty('--said', said ? `${said + 8}px` : '0px'))
  const View = $derived(views[app.page])
  const problem = $derived(app.state?.host.problem)
  const hot = $derived((app.state?.gpus ?? []).filter((g) => app.samples[g.bdf]?.hot))

  function close() {
    if (menu) burger?.focus({ preventScroll: true })
    open = false
  }
  $effect(() => {
    void app.page
    void narrow.current
    untrack(close)
  })
  // With several cards their row scrolls: the chosen one has to be in sight, also once the
  // letters arrive or the screen turns.
  const bdf = $derived(app.gpu?.bdf)
  $effect(() => {
    void bdf
    const row = strip
    const chosen = row?.querySelector('[aria-pressed="true"]')
    if (!row || !chosen) return
    const sizes = new ResizeObserver(() => {
      const [r, b] = [row.getBoundingClientRect(), chosen.getBoundingClientRect()]
      row.scrollLeft += b.left - r.left - (r.width - b.width) / 2
    })
    sizes.observe(row)
    sizes.observe(chosen)
    return () => sizes.disconnect()
  })
  $effect(() => app.tell())
  // The card only matters on pages about one card.
  const perCard = $derived(!['overview', 'downloads', 'doctor', 'settings'].includes(app.page))

  app.start()
</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && close()} />

{#if app.session && !app.session.authenticated}
  <Login />
{:else if !app.state}
  <main class="wait"><p role="status">{app.error || t('Leyendo la tarjeta…', 'Reading the card…')}</p></main>
{:else}
  <div class="shell" style:--head="{head}px">
    <button class="btn skip" onclick={() => content?.focus()} disabled={menu}>{t('Saltar al contenido', 'Skip to content')}</button>
    <header class="top" bind:offsetHeight={head}>
      <div class="brand"><a href="#/overview" aria-label="Cefiro GPU Manager" onclick={close}><Logo /></a></div>
      {#if app.state.host.hostname}
        <div class="host" title={app.state.host.hostname}>
          <Icon name="server" size={18} />
          <span>{app.state.host.hostname}</span>
        </div>
      {/if}
      <div class="scope">
        {#if perCard && app.state.gpus.length > 1}
          <div class="segmented cards" bind:this={strip} role="group" aria-label={t('Tarjeta', 'Card')}>
            {#each app.state.gpus as g (g.bdf)}
              <button aria-pressed={app.gpu?.bdf === g.bdf} onclick={() => app.choose(g.bdf)}>
                <span>{cardModel(g, app.state.gpus)} <span class="mono">{g.bdf.slice(5)}</span></span>
                <!-- The same card as on the overview, small: it tells them apart at a glance. -->
                <span class="split" aria-hidden="true">{#each memorySplit(g) as p (p.key)}<i style:flex-grow={p.size} style:background={p.rest ? 'var(--line-strong)' : p.color}></i>{/each}</span>
              </button>
            {/each}
          </div>
        {:else if perCard && app.gpu}
          <div class="single"><strong>{app.gpu.model}</strong> <span class="mono muted">{app.gpu.bdf.slice(5)}</span></div>
        {/if}
      </div>
      <div class="tools">
        {#if app.session?.simulated}
          <span class="demo" title={t('Equipo simulado', 'Simulated machine')}>Demo</span>
        {/if}
        {#if app.readOnly}
          <span class="read-only" title={t('Puedes verlo todo y revisar los planes, pero no cambiar nada en el equipo.', 'You can see everything and review plans, but not change anything on the machine.')}><Pill tone="warn"><Icon name="lock" size={14} />{t('Solo lectura', 'Read-only')}</Pill></span>
        {/if}
        <button class="btn quiet small language" onclick={() => lang.set(lang.value === 'es' ? 'en' : 'es')} aria-label={t('Cambiar idioma a inglés', 'Switch language to Spanish')} title={t('Switch to English', 'Cambiar a español')}>
          <Icon name="globe" size={17} />{lang.value.toUpperCase()}
        </button>
        <button class="btn quiet small square look" onclick={() => theme.set(theme.dark ? 'light' : 'dark')} aria-label={theme.dark ? t('Usar el tema claro', 'Use the light theme') : t('Usar el tema oscuro', 'Use the dark theme')}><Icon name={theme.dark ? 'sun' : 'moon'} size={18} /></button>
        <button class="btn quiet small square burger" bind:this={burger} aria-expanded={menu} aria-controls="sections" aria-label={t('Menú', 'Menu')} onclick={() => (open = !open)} onkeydown={(e) => e.repeat && e.key === 'Enter' && e.preventDefault()}><Icon name={open ? 'close' : 'menu'} size={20} /></button>
      </div>
    </header>

    <aside id="sections" class={{ open: menu }}>
      <nav aria-label={t('Secciones', 'Sections')}>
        {#each nav as group, i (i)}
          <div role="group" aria-labelledby="nav-{i}">
            <p class="section-tag" id="nav-{i}">{group.name}</p>
            {#each group.items as p (p)}
              <a href="#/{p}" aria-current={app.page === p ? 'page' : undefined} onclick={close}><Icon name={p} size={18} /> {pageName(p)}</a>
            {/each}
          </div>
        {/each}
      </nav>
      <p class="about">
        {#if app.state.host.hostname}<strong>{app.state.host.hostname}</strong>{/if}
        <span class="small">{app.state.host.osName}</span>
        <span class="mono">Cefiro {app.state.version}</span>
      </p>
    </aside>

    <main inert={menu} bind:this={content} tabindex="-1">
      <!-- Said in sight, wherever the button that failed was. -->
      <div class="stack banners now" bind:offsetHeight={said}>
        {#if !app.online}<Notice level="warn" title={t('Sin conexión con Cefiro. Reintentando…', 'Connection to Cefiro lost. Trying again…')} />{/if}
        {#if app.error}
          <Notice level="danger" title={app.error}><button class="btn small dismiss" onclick={() => (app.error = '')}>{t('Entendido', 'Got it')}</button></Notice>
        {/if}
      </div>
      <div class="stack banners">
        {#each hot as g (g.bdf)}
          {const c = $derived(app.samples[g.bdf]?.temps?.find((x) => x.key === 'pkg')?.c)}
          {const silent = $derived(app.samples[g.bdf]?.mode === 'silent')}
          {const name = $derived(`${cardModel(g, app.state.gpus)} (${g.bdf.slice(5)})`)}
          <Notice level="danger" title={silent ? t(`La ${name} pasaba de la temperatura de aviso cuando se leyó por última vez`, `The ${name} was above the warning temperature when it was last read`) : t(`La ${name} pasa de la temperatura de aviso`, `The ${name} is above the warning temperature`)} help={silent ? '' : t('Es más que el límite que hay puesto en «Historial y ajustes».', 'That is more than the limit set in “History and settings”.')}>
            <!-- The figure changes every second: read aloud once is enough. -->
            <p>{#if c !== undefined}<strong class="num" aria-live="off">{num(c)} °C.</strong>{/if} {#if silent}{t('Ahora mismo no se puede leer, así que no se sabe a cuánto está.', 'It cannot be read right now, so its temperature is not known.')}{/if} {t('Quítale carga y comprueba que el ventilador gira y que a la caja le entra aire.', 'Take some load off it, and check that the fan spins and that air gets into the case.')} <a href="#/monitor" onclick={() => app.choose(g.bdf)}>{t('Ver las temperaturas', 'See the temperatures')}</a></p>
          </Notice>
        {/each}
        {#if problem}
          <Notice level="block" title={t('El contenedor no tiene los permisos que necesita', 'The container lacks the permissions it needs')}>
            {#if problem === 'rootless'}
              <p>{t('Este Docker funciona sin root (rootless o userns-remap), así que no puede llegar a la tarjeta. Usa el Docker del sistema o instala Cefiro en el host con deploy/install.sh.', 'This Docker runs without root (rootless or userns-remap), so it cannot reach the card. Use the system’s Docker, or install Cefiro on the host with deploy/install.sh.')}</p>
            {:else}
              <p>{t('Revisa que el docker-compose.yml tenga «privileged: true» y «pid: host», y vuelve a crear el contenedor.', 'Check that docker-compose.yml has “privileged: true” and “pid: host”, and create the container again.')} <code>{problem}</code></p>
            {/if}
          </Notice>
        {/if}
        {#if app.running}
          {const j = $derived(app.running)}
          {const steps = $derived(j.steps ?? [])}
          <button class="btn running" onclick={() => (app.openJob = j.id)}>
            <span>{tx(j.title)}</span><span class="num muted">{num((steps.reduce((a, s) => a + (s.status === 'done' ? 1 : s.status === 'running' ? s.progress || 0 : 0), 0) / Math.max(1, steps.length)) * 100)} %</span>
          </button>
        {/if}
      </div>

      <!-- What a card left behind in the boot files can only be removed once it is gone. -->
      {#if app.gpu || !perCard || app.page === 'boot'}
        <View />
      {:else}
        <Overview />
      {/if}
    </main>
  </div>
  {#if app.plan}{#key app.plan.id}<PlanDialog plan={app.plan} />{/key}{/if}
  {#if app.job}{#key app.job.id}<JobDialog job={app.job} />{/key}{/if}
{/if}

<style>
  .wait {
    display: grid;
    place-items: center;
    min-height: 100dvh;
    padding: 24px;
    color: var(--ink-2);
  }
  .skip {
    position: fixed;
    top: 8px;
    left: 8px;
    z-index: 6;
    transform: translateY(-150%);
  }
  .skip:focus {
    transform: none;
  }
  main:focus {
    outline: none;
  }
  .shell {
    --rail: 236px;
    display: grid;
    grid-template-columns: var(--rail) minmax(0, 1fr);
    grid-template-rows: var(--top) 1fr;
    min-height: 100dvh;
  }
  .top {
    grid-column: 1 / -1;
    position: sticky;
    z-index: 5;
    top: 0;
    display: flex;
    align-items: center;
    gap: 20px;
    height: var(--top);
    padding-right: 24px;
    border-bottom: 1px solid var(--line);
    background: var(--surface);
  }
  .brand {
    flex: none;
    display: flex;
    align-items: center;
    width: var(--rail);
    height: 100%;
    padding: 0 20px;
    border-right: 1px solid var(--line);
  }
  .brand a {
    text-decoration: none;
  }
  .host,
  .single {
    display: flex;
    align-items: center;
    gap: 9px;
  }
  .host {
    max-width: min(20vw, 260px);
    min-width: 0;
    color: var(--ink-2);
    font-weight: 500;
  }
  .host span {
    overflow: hidden;
    white-space: nowrap;
    text-overflow: ellipsis;
  }
  .host + .scope:not(:empty) {
    padding-left: 20px;
    border-left: 1px solid var(--line);
  }
  .single {
    min-height: 28px;
    flex-wrap: wrap;
    gap: 0 8px;
    overflow-wrap: anywhere;
  }
  .scope {
    flex: 1 1 0;
    min-width: 0;
    display: flex;
    align-items: center;
  }
  .cards {
    flex: 0 1 auto;
    flex-wrap: nowrap;
    min-width: 0;
    overflow-x: auto;
  }
  .cards button {
    display: grid;
    gap: 4px;
    padding: 4px 12px 6px;
    line-height: 20px;
    text-align: left;
    white-space: nowrap;
  }
  .cards button[aria-pressed='true'] {
    background: var(--accent-soft);
    box-shadow: inset 0 0 0 1px color-mix(in srgb, var(--accent) 50%, transparent);
  }
  .cards .mono {
    font-size: 12px;
    font-weight: 400;
  }
  .split {
    display: flex;
    gap: 1px;
    height: 4px;
  }
  .split i {
    flex: 1 1 0;
    min-width: 2px;
    forced-color-adjust: none;
  }
  .tools {
    flex: none;
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .demo {
    padding: 2px 8px;
    border-radius: 5px;
    background: var(--hover);
    color: var(--ink-2);
    font-size: 12px;
    font-weight: 550;
  }
  .language {
    padding-inline: 8px;
    margin-left: 4px;
    gap: 6px;
  }
  .btn.square {
    width: 36px;
    min-height: 36px;
    padding: 0;
  }
  .burger {
    display: none;
  }
  aside {
    position: sticky;
    top: var(--top);
    height: calc(100dvh - var(--top));
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 24px;
    padding: 28px 14px 20px;
    border-right: 1px solid var(--line);
    background: var(--side);
  }
  nav {
    display: grid;
    gap: 28px;
  }
  nav > div {
    display: grid;
    gap: 2px;
  }
  .section-tag {
    margin-bottom: 8px;
    padding: 0 12px;
  }
  nav a {
    display: flex;
    align-items: center;
    gap: 12px;
    min-height: 40px;
    padding: 6px 12px;
    font-weight: 480;
    border-radius: 8px;
    color: var(--ink-2);
    text-decoration: none;
    transition: background-color 150ms var(--ease);
  }
  nav a:hover {
    background: var(--hover);
  }
  nav a[aria-current] {
    background: var(--accent-soft);
    color: var(--accent);
    font-weight: 570;
  }
  .about {
    display: grid;
    gap: 4px;
    margin-top: auto;
    padding: 16px 10px 0;
    border-top: 1px solid var(--line);
    color: var(--ink-2);
    overflow-wrap: anywhere;
  }
  .about strong {
    display: none;
    color: var(--ink);
  }
  .about .mono {
    margin-top: 4px;
    font-size: 12px;
    color: var(--ink-3);
  }
  /* Its content fits the room it has, which with the menu at its side is not that of the window. */
  main {
    container: page / inline-size;
    width: 100%;
    padding: 0 32px 64px;
    background: var(--canvas);
  }
  .banners:not(:empty) {
    gap: 8px;
    margin-top: 20px;
  }
  .banners:not(:has(*)) {
    display: none;
  }
  .now {
    position: sticky;
    z-index: 3;
    top: calc(var(--head) + 8px);
  }
  .now :global(.notice) {
    box-shadow: var(--shadow-over);
  }
  .running {
    justify-content: space-between;
    border-color: var(--accent);
    width: 100%;
    text-align: left;
  }
  .running .num {
    flex: none;
    white-space: nowrap;
  }
  .dismiss {
    justify-self: start;
  }
  @media (max-width: 1080px) {
    .about strong {
      display: block;
    }
    .host {
      display: none;
    }
    .host + .scope:not(:empty) {
      padding-left: 0;
      border-left: 0;
    }
  }
  @media (max-width: 860px) {
    .shell {
      grid-template-columns: minmax(0, 1fr);
      grid-template-rows: auto 1fr;
    }
    .top {
      flex-wrap: wrap;
      gap: 0 8px;
      height: auto;
      padding: 0 8px 0 16px;
    }
    .brand {
      flex: 1;
      width: auto;
      height: var(--top);
      padding: 0;
      border: 0;
    }
    .scope {
      order: 1;
      flex: 1 0 100%;
      padding: 0 8px 8px 0;
    }
    .scope:not(:has(.cards, .single)),
    .shell:has(aside.open) .scope {
      display: none;
    }
    .single {
      min-height: 20px;
      font-size: 13px;
    }
    .cards,
    .cards button {
      flex: 1 1 0;
    }
    .btn.square {
      width: 44px;
      min-height: 44px;
    }
    .burger {
      display: inline-flex;
    }
    aside {
      display: none;
    }
    aside.open {
      display: flex;
      position: fixed;
      z-index: 4;
      inset: var(--top) 0 0;
      height: auto;
      padding: 20px 8px;
      border: 0;
    }
    nav a {
      height: 44px;
    }
    main {
      padding: 0 16px 48px;
    }
  }
  /* Low, as with a lot of zoom: what stays on screen would leave no room for the page. */
  @media (max-width: 860px) and (max-height: 480px) {
    .top {
      position: static;
    }
    .shell:has(aside.open, .burger:focus-visible) .top {
      position: sticky;
    }
    /* Only what went wrong stays, and never over more than half of the page. */
    .now {
      top: 8px;
      max-height: 50dvh;
      overflow-y: auto;
    }
    .now:not(:has(:global(.danger))) {
      position: static;
    }
    .now > :global(.warn:has(~ .danger)) {
      display: none;
    }
  }
  @media (pointer: coarse) {
    .btn.square {
      width: 44px;
      min-height: 44px;
    }
    nav a {
      height: 44px;
    }
    .cards button {
      min-height: 44px;
    }
  }
  /* The theme is also in the settings. */
  @media (max-width: 480px) {
    .language,
    .top:has(.read-only) .look {
      display: none;
    }
    .tools {
      gap: 4px;
    }
    .top:has(.read-only) .brand {
      flex-basis: 44px;
      min-width: 40px;
    }
  }
  @media (max-width: 380px) {
    .top:has(.read-only) .brand :global(.name) {
      display: none;
    }
  }
</style>
