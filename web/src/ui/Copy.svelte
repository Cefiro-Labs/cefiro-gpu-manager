<script lang="ts">
  // Something to paste elsewhere, with a button that copies it.
  import { t } from '../lib/i18n.svelte'
  let { text }: { text: string } = $props()
  let done = $state(false)
  let code = $state<HTMLElement>()
  let timer: ReturnType<typeof setTimeout> | null = null

  $effect(() => () => {
    if (timer !== null) clearTimeout(timer)
  })

  async function copy() {
    try {
      await navigator.clipboard.writeText(text)
    } catch {
      // Without HTTPS browsers do not offer it: the old way still works.
      const r = document.createRange()
      if (!code) return
      r.selectNodeContents(code)
      const s = getSelection()
      s?.removeAllRanges()
      s?.addRange(r)
      if (!document.execCommand('copy')) return
      s?.removeAllRanges()
    }
    done = true
    if (timer !== null) clearTimeout(timer)
    timer = setTimeout(() => {
      done = false
      timer = null
    }, 2000)
  }
</script>

<span class="copy"><code bind:this={code}>{text}</code><button class="btn small" onclick={copy}>{done ? t('Copiado', 'Copied') : t('Copiar', 'Copy')}</button></span>

<style>
  .copy {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px 12px;
  }
  code {
    padding: 5px 10px;
    border: 1px solid var(--line);
    border-radius: 8px;
    background: var(--sunken);
  }
</style>
