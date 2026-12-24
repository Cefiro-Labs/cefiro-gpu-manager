import { gb } from './format'
import { t } from './i18n.svelte'
import type { Engine, GPU, Sample, User, VF } from './types'

/** Each partition keeps its colour everywhere. Past the eighth there are no more
 * colours that can be told apart, so the rest share a grey and go by number. */
export const vfColor = (n: number) => `var(--c${n >= 1 && n <= 8 ? n : 0})`

/** People know their machines by name. The number some hypervisors give is only for
 * those without one; the server adds it when two share a name. */
export const userName = (u: User) => u.name || `${u.kind === 'vm' ? 'VM' : ''} ${u.id}`.trim()

/** What a card is: its model and, when there are more of that model, who makes it. */
export const cardModel = (g: GPU, all: GPU[] = []) => (all.some((o) => o.bdf !== g.bdf && o.model === g.model) ? `${g.model} ${g.board}`.trim() : g.model)
/** What to call a card, so that it is not taken for another: with its address when nothing else tells them apart. */
export const cardName = (g: GPU, all: GPU[] = []) => {
  const name = cardModel(g, all)
  return all.some((o) => o.bdf !== g.bdf && cardModel(o, all) === name) ? `${name} ${g.bdf.slice(5)}` : name
}

/** Who has the card or a partition of it, with the colour of theirs. */
export const assigned = (g: GPU): { u: User; color: string }[] => [...g.vfs.flatMap((v) => v.users.map((u) => ({ u, color: vfColor(v.n) }))), ...g.users.map((u) => ({ u, color: 'var(--c0)' }))]
/** Who is working with it right now. */
export const holders = (g: GPU) => assigned(g).filter((x) => x.u.running)

export function vfTitle(v: Pick<VF, 'n' | 'label'>): string {
  return v.label || t(`Partición ${v.n}`, `Partition ${v.n}`)
}

/** What to say when the saved split has more partitions than the card takes, as after
 * writing an FWDATA that allows fewer. Empty when it fits, now or after the restart. */
export function misfit(g: GPU): string {
  const n = g.sriov.desired?.vfs.length ?? 0
  if (!g.totalVfs || n <= Math.max(g.totalVfs, g.nextVfs ?? 0)) return ''
  return t(`Tu reparto guardado usa ${n} particiones y la tarjeta solo admite ${g.totalVfs}`, `Your saved split uses ${n} partitions and the card only takes ${g.totalVfs}`)
}

/** The saved split does not fit now, and will with the FWDATA that waits for the restart. */
export const later = (g: GPU) => {
  const n = g.sriov.desired?.vfs.length ?? 0
  return n > g.hwTotalVfs && n <= (g.nextVfs ?? 0)
}

/** Fraction of the GPU's time each function gets when all of them want it. */
export function shares(quanta: number[]): number[] {
  const sum = quanta.reduce((a, b) => a + b, 0)
  return quanta.map((q) => (sum > 0 ? q / sum : 0))
}

/** A block of the card drawn to scale. */
export interface Segment {
  key: string
  title: string
  detail: string
  size: number
  color: string
  /** Not a partition: what stays on the host. */
  rest?: boolean
  /** How much of the GPU it is using now, in percent. */
  load?: number
}

export const busiest = (engines: Engine[] | null | undefined): Engine | undefined => engines?.reduce<Engine | undefined>((a, e) => (a && a.pct >= e.pct ? a : e), undefined)

/** How the memory of a card is split right now. */
export function memorySplit(g: GPU, s?: Sample): Segment[] {
  const known = g.vfs.every((v) => v.vram >= 0)
  const total = g.sriov.usableVram || g.vramBytes
  const each = total / (g.vfs.length + 1)
  const used = g.vfs.reduce((a, v) => a + (known ? v.vram : each), 0)
  const load = (n: number) => busiest(s?.funcs?.find((f) => f.n === n)?.engines)?.pct
  return [
    ...g.vfs.map((v) => {
      const who = v.users.find((u) => u.running) ?? v.users[0]
      return {
        key: String(v.n),
        title: v.label || (who ? userName(who) : vfTitle(v)),
        detail: known ? gb(v.vram) : t('tamaño desconocido', 'size unknown'),
        size: known ? v.vram : each,
        color: vfColor(v.n),
        load: load(v.n),
      }
    }),
    { key: 'host', title: 'Host', detail: known ? gb(Math.max(0, total - used)) : t('tamaño desconocido', 'size unknown'), size: Math.max(total - used, total / 200), color: 'var(--c0)', rest: true, load: load(0) },
  ]
}
