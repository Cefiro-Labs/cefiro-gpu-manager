<script lang="ts">
  import { errorText } from '../lib/api'
  import { app } from '../lib/app.svelte'
  import { afterName, isAside } from '../lib/format'
  import { t, tx } from '../lib/i18n.svelte'
  import type { Plan } from '../lib/types'
  import Changes from './Changes.svelte'
  import Dialog from './Dialog.svelte'
  import Notice from './Notice.svelte'
  import Pill from './Pill.svelte'

  let { plan }: { plan: Plan } = $props()

  let acks = $state<Record<string, boolean>>({})
  let phrase = $state('')
  let sending = $state(false)
  let error = $state('')

  const blocked = $derived(plan.notices.some((n) => n.level === 'block'))
  const locked = $derived(app.readOnly && !plan.local)
  const ready = $derived(
    !blocked && !locked && !sending && plan.notices.every((n) => !n.ack || acks[n.code]) && (!plan.phrase || phrase === plan.phrase),
  )
  const risk = $derived(
    ({
      safe: { tone: 'plain', text: t('Se puede deshacer al momento', 'Can be undone at once') },
      caution: { tone: 'warn', text: t('Con cuidado', 'With care') },
      danger: { tone: 'bad', text: t('Delicado', 'Delicate') },
      critical: { tone: 'bad', text: t('Escribe el firmware de la tarjeta', "Writes the card's firmware") },
    } as const)[plan.risk],
  )
  const order = { block: 0, danger: 1, warn: 2, info: 3 }
  const notices = $derived([...plan.notices].sort((a, b) => order[a.level] - order[b.level]))

  async function apply() {
    if (!ready) return
    sending = true
    error = ''
    try {
      await app.apply(
        Object.keys(acks).filter((k) => acks[k]),
        phrase,
      )
    } catch (e) {
      error = errorText(e)
    } finally {
      sending = false
    }
  }
</script>

<Dialog title={tx(plan.title)} context={[app.state?.host.hostname, plan.gpu].filter(Boolean).join(' · ')} onclose={() => { if (!sending) app.plan = null }}>
  <div class="stack tight">
    <p>{tx(plan.summary)}</p>
    <div class="row">
      <Pill tone={risk.tone}>{risk.text}</Pill>
      <Pill tone={plan.after === 'none' || plan.after === 'next' ? 'plain' : 'warn'}>{afterName(plan.after)}</Pill>
    </div>
  </div>

  {#if notices.length}
    <div class="stack tight">
      {#each notices as n}
        {const aside = $derived(isAside(n))}
        <Notice level={n.level} title={tx(n.title)} help={aside ? tx(n.body) : ''}>
          {#if tx(n.body) && !aside}<p class="lines">{tx(n.body)}</p>{/if}
          {#if tx(n.fix)}<p><strong>{t('Qué hacer:', 'What to do:')}</strong> {tx(n.fix)}</p>{/if}
          {#if n.ack && !blocked}
            <label class="row ack"><input type="checkbox" bind:checked={acks[n.code]} /> {t('Lo entiendo y quiero seguir', 'I understand and want to go on')}</label>
          {/if}
        </Notice>
      {/each}
    </div>
  {/if}

  {#if plan.changes.length}
    <section>
      <h3>{t('Qué cambia', 'What changes')}</h3>
      <Changes changes={plan.changes} />
    </section>
  {/if}

  {#if plan.steps.length}
    <details>
      <summary>{plan.steps.length === 1 ? t('Ver el paso y los comandos exactos', 'See the step and the exact commands') : t(`Ver los ${plan.steps.length} pasos y los comandos exactos`, `See the ${plan.steps.length} steps and the exact commands`)}</summary>
      <ol class="steps">
        {#each plan.steps as s, i}
          <li>
            <span class="muted num">{i + 1}</span>
            <div class="stack tight">
              <p>{tx(s.title)}</p>
              {#if s.commands?.length}<pre>{s.commands.join('\n')}</pre>{/if}
              {#if s.file}
                <p class="small muted">{t('Archivo', 'File')} <code>{s.file}</code></p>
                {#if s.content}<pre>{s.content}</pre>{/if}
              {/if}
            </div>
          </li>
        {/each}
      </ol>
    </details>
  {/if}

  {#if plan.afterDo.length}
    <section class="stack tight">
      <h3>{t('Después', 'Afterwards')}</h3>
      {#each plan.afterDo as n}
        <div><p><strong>{tx(n.title)}</strong></p><p class="muted lines">{tx(n.body)}</p></div>
      {/each}
    </section>
  {/if}

  {#if tx(plan.rollback)}
    <section class="stack tight">
      <h3>{t('Cómo volver atrás', 'How to go back')}</h3>
      <p class="muted">{tx(plan.rollback)}</p>
    </section>
  {/if}

  {#if plan.phrase && !blocked && !locked}
    <label class="stack tight">
      <span>{t('Para confirmar, escribe', 'To confirm, type')} <strong class="mono">{plan.phrase}</strong></span>
      <input class="field" bind:value={phrase} autocomplete="off" spellcheck="false" onkeydown={(e) => { if (e.key === 'Enter' && ready) { e.preventDefault(); void apply() } }} />
    </label>
  {/if}
  {#if locked}
    <Notice title={t('Solo lectura', 'Read-only')}>
      <p>{t('Cefiro se ha iniciado sin permiso para cambiar nada. Quita CEFIRO_GPU_MANAGER_READONLY para aplicarlo.', 'Cefiro was started without permission to change anything. Remove CEFIRO_GPU_MANAGER_READONLY to apply it.')}</p>
    </Notice>
  {/if}
  {#if error}<Notice level="danger" title={error} />{/if}

  {#snippet footer()}
    <button class="btn" disabled={sending} onclick={() => (app.plan = null)}>{t('Cancelar', 'Cancel')}</button>
    <button class="btn {plan.risk === 'critical' || plan.risk === 'danger' ? 'danger' : 'primary'}" disabled={!ready} onclick={apply}>
      {blocked ? t('No se puede aplicar todavía', 'Cannot be applied yet') : t('Aplicar', 'Apply')}
    </button>
  {/snippet}
</Dialog>

<style>
  .ack {
    flex-wrap: nowrap;
    align-items: start;
    margin-top: 4px;
    font-weight: 500;
    cursor: pointer;
  }
  @media (pointer: coarse) {
    .ack {
      padding-block: 12px;
    }
  }
  .steps {
    display: grid;
    gap: 16px;
    margin-top: 16px;
  }
  .steps li {
    display: grid;
    grid-template-columns: 16px minmax(0, 1fr);
    gap: 8px 12px;
  }
  pre {
    max-height: 320px;
  }
</style>
