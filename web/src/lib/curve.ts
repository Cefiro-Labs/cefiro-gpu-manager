/** What the charts need to turn readings into a drawing. */

export type Values = (number | null)[]

/** Readings with the nearest ones averaged in, and what each average hides. */
export interface Soft {
  mean: Values
  low: Values
  high: Values
}

/** Averages each reading with those up to r places away, the closest weighing the most.
 * It never reaches over a gap, nor fills one. */
export function soften(v: Values, r: number): Soft {
  const out: Soft = { mean: [], low: [], high: [] }
  for (let i = 0; i < v.length; i++) {
    const own = v[i] ?? null
    if (own === null) {
      out.mean.push(null)
      out.low.push(null)
      out.high.push(null)
      continue
    }
    let sum = own * (r + 1)
    let weight = r + 1
    let low = own
    let high = own
    for (const side of [-1, 1])
      for (let k = 1; k <= r; k++) {
        const n = v[i + side * k] ?? null
        if (n === null) break
        sum += n * (r + 1 - k)
        weight += r + 1 - k
        low = Math.min(low, n)
        high = Math.max(high, n)
      }
    out.mean.push(sum / weight)
    out.low.push(low)
    out.high.push(high)
  }
  return out
}

/** Joins the readings on both sides of a gap that is no longer than `most`: one that came
 * late is not an interruption. Longer ones stay. */
export function join(v: Values, most: number): Values {
  const out = [...v]
  let last = -1
  v.forEach((n, i) => {
    if (n === null) return
    const missing = i - last - 1
    const a = v[last] ?? null
    if (a !== null && missing > 0 && missing <= most) for (let k = 1; k <= missing; k++) out[last + k] = a + ((n - a) * k) / (missing + 1)
    last = i
  })
  return out
}

export type Point = [x: number, y: number]

/** The stretches without gaps, with one point in every `keep`. Which ones does not
 * depend on where the period starts, or the line would tremble as it advances. */
export function stretches(v: Values, keep: number, first: number, at: (i: number, v: number) => Point): Point[][] {
  const out: Point[][] = []
  let now: Point[] | null = null
  for (let i = 0; i < v.length; i++) {
    const n = v[i] ?? null
    if (n === null) {
      now = null
      continue
    }
    const edge = !now || (v[i + 1] ?? null) === null
    if (!now) out.push((now = []))
    if (edge || (first + i) % keep === 0) now.push(at(i, n))
  }
  return out
}

/** A curve that goes through every point and never beyond them: no peak or dip that is
 * not in the readings (Fritsch and Carlson). */
export function curve(p: Point[]): string {
  const f = (x: number) => x.toFixed(1)
  if (p.length < 3) return p.map(([x, y], i) => `${i ? 'L' : 'M'}${f(x)} ${f(y)}`).join('')
  const parts = p.slice(1).map((q, i) => {
    const from = p[i]!
    const wide = q[0] - from[0]
    return { from, to: q, wide, slope: wide ? (q[1] - from[1]) / wide : 0 }
  })
  /** The slope at the end of a part, given the one that follows. */
  const between = (a: (typeof parts)[number], b?: (typeof parts)[number]) => {
    if (!b) return a.slope
    if (a.slope * b.slope <= 0) return 0
    const w = a.wide + b.wide
    return (3 * w) / ((w + b.wide) / a.slope + (w + a.wide) / b.slope)
  }
  let d = ''
  let before = 0
  parts.forEach((x, i) => {
    if (!i) {
      d = `M${f(x.from[0])} ${f(x.from[1])}`
      before = x.slope
    }
    const after = between(x, parts[i + 1])
    const h = x.wide / 3
    d += `C${f(x.from[0] + h)} ${f(x.from[1] + before * h)} ${f(x.to[0] - h)} ${f(x.to[1] - after * h)} ${f(x.to[0])} ${f(x.to[1])}`
    before = after
  })
  return d
}

/** Round levels from 0 up to the first one that is not under the peak. */
export function levels(peak: number, most: number): number[] {
  if (!(peak > 0)) return [0, 1]
  const p = 10 ** Math.floor(Math.log10(peak / most))
  const step = [1, 2, 2.5, 5, 10, 20].map((m) => m * p).find((s) => Math.ceil(peak / s - 1e-9) <= most) ?? peak
  return Array.from({ length: Math.max(1, Math.ceil(peak / step - 1e-9)) + 1 }, (_, i) => i * step)
}

const minute = 60e3
const hour = 60 * minute
const day = 24 * hour
const steps = [minute, 2 * minute, 5 * minute, 10 * minute, 15 * minute, 30 * minute, hour, 2 * hour, 3 * hour, 4 * hour, 6 * hour, 12 * hour, day, 2 * day]

/** Round moments of the clock on the wall, no more than fit. */
export function moments(from: number, to: number, most: number): { at: number[]; step: number } {
  const step = steps.find((s) => (to - from) / s <= Math.max(1, most)) ?? 7 * day
  const off = -new Date(to).getTimezoneOffset() * minute
  const at: number[] = []
  for (let t = Math.ceil((from + off) / step) * step - off; t <= to; t += step) at.push(t)
  return { at, step }
}
