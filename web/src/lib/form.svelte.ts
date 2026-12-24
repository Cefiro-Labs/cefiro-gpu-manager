import { untrack } from 'svelte'

/**
 * Keeps a form in step with the machine. It starts from what is in force and goes on
 * following it until the person changes something. From then on nothing that happens
 * in the background erases it: only another topic (another card, or the edits already
 * applied) starts it over, or the function returned, which discards the edits.
 */
export function follow<T>(o: { topic: () => string; live: () => T | null | undefined; form: () => T; start: (v: T) => void }) {
  let topic: string | undefined
  let base = ''
  function begin(v: T) {
    base = JSON.stringify(v)
    o.start(v)
  }
  $effect(() => {
    const t = o.topic()
    const v = o.live()
    if (!v) return
    untrack(() => {
      const live = JSON.stringify(v)
      const form = JSON.stringify(o.form())
      if (t === topic && (live === base || (form !== base && form !== live))) return
      topic = t
      begin(v)
    })
  })
  return () => {
    const v = o.live()
    if (v) begin(v)
  }
}
