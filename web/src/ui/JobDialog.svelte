<script lang="ts">
  import { errorText, get, post } from '../lib/api'
  import { app } from '../lib/app.svelte'
  import { num } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { Job } from '../lib/types'
  import Dialog from './Dialog.svelte'
  import Mark from './Mark.svelte'
  import Notice from './Notice.svelte'

  let { job }: { job: Job } = $props()
  let logEl = $state<HTMLPreElement>()
  let error = $state('')
  let cancelling = $state(false)

  const flashing = $derived(job.status === 'running' && job.noCancel)

  $effect(() => {
    void job.log?.length
    if (logEl) logEl.scrollTop = logEl.scrollHeight
  })
  // Lists of jobs come without their logs. Asked for only once per phase: a job with no steps has none.
  let asked = ''
  $effect(() => {
    const key = `${job.id}:${job.finished ? 1 : 0}`
    if (job.log?.length || asked === key) return
    asked = key
    const id = job.id
    get<Job>('jobs/' + id).then(
      (j) => {
        if (!j?.id) return
        const cur = app.jobs[j.id]
        if (cur?.finished && !j.finished) return
        if (cur?.log?.length && (j.log?.length ?? 0) < cur.log.length) return
        app.jobs = { ...app.jobs, [j.id]: j }
      },
      () => {},
    )
  })

  async function cancel() {
    if (cancelling) return
    cancelling = true
    error = ''
    try {
      await post(`jobs/${job.id}/cancel`)
    } catch (e) {
      error = errorText(e)
      cancelling = false
    }
  }
</script>

<Dialog title={tx(job.title)} context={job.gpu} onclose={() => (app.openJob = '')}>
  {#if job.status === 'done'}
    <Notice level="ok" title={t('Hecho', 'Done')}>
      {#if !job.afterDo?.length}<p>{t('No hace falta nada más.', 'Nothing else is needed.')}</p>{/if}
    </Notice>
  {:else if job.loose}
    <Notice level="warn" title={t('No se sabe si ha terminado', 'There is no telling whether it has finished')}>
      <p>{tx(job.error)}</p>
    </Notice>
  {:else if job.status === 'failed'}
    <Notice level="danger" title={t('No se ha completado', 'It was not completed')}>
      <p>{tx(job.error)}</p>
    </Notice>
  {:else if flashing}
    <Notice level="warn" title={t('No apagues ni reinicies el host', 'Do not turn off or restart the host')} help={t('Cerrar esta ventana o el navegador no lo detiene.', 'Closing this window or the browser does not stop it.')}>
      <p>{t('Este paso no se puede interrumpir.', 'This step cannot be interrupted.')}</p>
    </Notice>
  {/if}

  {#if job.finished && job.afterDo?.length}
    <section class="stack tight">
      <h3>{t('Lo que falta por hacer', 'What is left to do')}</h3>
      {#each job.afterDo as n}
        <Notice level="warn" title={tx(n.title)}><p class="lines">{tx(n.body)}</p>{#if tx(n.fix)}<p>{tx(n.fix)}</p>{/if}</Notice>
      {/each}
    </section>
  {/if}

  <ol>
    {#each job.steps ?? [] as s}
      <li class={s.status}>
        {#if s.status === 'done'}<Mark level="ok" label={t('Hecho', 'Done')} />{:else if s.status === 'failed'}<Mark level="fail" label={t('Falló', 'Failed')} />{:else if s.status === 'running'}<span class="turn" role="img" aria-label={t('En marcha', 'Running')}></span>{:else}<span class="turn"></span>{/if}
        <div>
          <p>{tx(s.title)}{#if s.status === 'skipped'}{' '}<span class="muted small">({t('no se ha hecho', 'not done')})</span>{/if}</p>
          {#if s.status === 'running' && s.progress > 0}
            <div class="row bar">
              <progress max="1" value={s.progress}></progress>
              <span class="num small">{num(s.progress * 100)} %</span>
            </div>
          {/if}
        </div>
      </li>
    {/each}
  </ol>

  {#if job.log?.length}
    <details open={job.status !== 'done'}>
      <summary>{t('Registro', 'Log')}</summary>
      <pre bind:this={logEl}>{#each job.log as l}<span class={l.kind}>{l.kind === 'cmd' ? '$ ' : ''}{l.text}
</span>{/each}</pre>
    </details>
  {/if}
  {#if error}<Notice level="danger" title={error} />{/if}

  {#snippet footer()}
    {#if job.status === 'running'}
      <button class="btn" disabled={job.noCancel || cancelling} onclick={cancel}>{cancelling ? t('Parando…', 'Stopping…') : t('Parar tras este paso', 'Stop after this step')}</button>
    {/if}
    <button class="btn primary" onclick={() => (app.openJob = '')}>{job.finished ? t('Cerrar', 'Close') : t('Seguir en segundo plano', 'Continue in the background')}</button>
  {/snippet}
</Dialog>

<style>
  ol {
    display: grid;
    gap: 8px;
  }
  li {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 12px;
  }
  .pending,
  .skipped {
    color: var(--ink-3);
  }
  .turn {
    width: 12px;
    height: 12px;
    margin: 4px 2px;
    border-radius: 50%;
    border: 1.5px solid var(--line-strong);
  }
  .running .turn {
    border-color: var(--accent);
    border-right-color: transparent;
    animation: spin 0.9s linear infinite;
  }
  @keyframes spin {
    to {
      transform: rotate(1turn);
    }
  }
  .bar {
    flex-wrap: nowrap;
  }
  .bar span {
    white-space: nowrap;
  }
  pre {
    margin-top: 8px;
    max-height: 260px;
    overflow: auto;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
  .cmd {
    font-weight: 500;
  }
  .out {
    color: var(--ink-2);
  }
  .warn {
    color: var(--warning-ink);
  }
  .error {
    color: var(--critical-ink);
  }
</style>
