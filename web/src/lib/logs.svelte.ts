import { errorText, get } from './api'
import type { Logs } from './types'

/** Follows what the system writes about a card. Both must come from plain values. */
export function follow(card: () => string | undefined, boot: () => number, every: () => number) {
  let value = $state.raw<Logs | null>(null)
  let error = $state('')
  $effect(() => {
    const bdf = card()
    const n = boot()
    const wait = every()
    value = null
    error = ''
    if (!bdf) return
    let dead = false
    let timer = 0
    let rev = ''
    let over = false
    const read = async () => {
      try {
        const l = await get<Logs>(`gpus/${bdf}/logs?boot=${n}&rev=${encodeURIComponent(rev)}`)
        if (dead) return
        rev = l.rev
        if (!l.same) value = l
        over = !!value?.over
        error = ''
      } catch (e) {
        if (dead) return
        error = errorText(e)
      }
      if (!dead && !over) timer = window.setTimeout(read, wait)
    }
    void read()
    return () => {
      dead = true
      clearTimeout(timer)
    }
  })
  return {
    get value() {
      return value
    },
    get error() {
      return error
    },
  }
}
