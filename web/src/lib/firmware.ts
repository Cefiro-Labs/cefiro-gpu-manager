import type { Candidate, Component, FirmwareState, Profile } from './types'

/** What the library offers to a card. When the card cannot be asked, the versions on
 * screen are the remembered ones, and the server may have judged without them: what is
 * installed is not newer. Two builds of an option ROM may share a version, though, and
 * those of a card that answers have been compared. */
export function candidates(fw: FirmwareState | null): Candidate[] {
  const installed = (c: Candidate) =>
    c.verdict === 'upgrade' &&
    !(fw?.available && c.image.component.startsWith('oprom')) &&
    !!fw?.parts?.some((p) => p.component === c.image.component && p.version === c.image.version)
  return (fw?.candidates ?? []).map((c) => (installed(c) ? { ...c, verdict: 'same', recommended: false } : c))
}

/** A line of the list of a part: something from the library, what the card has, or both. */
export interface Row { version: string; golden: boolean; vfs?: number; profile?: Profile | null; installed: boolean; advised: boolean; image?: Candidate }

/** What a part has and what it could have, the installed one first. The library may
 * lack the installed one, but it is still what the rest is compared with.
 *
 * One is advised in each part: the newest safe one, or the golden, which stays the
 * one to have whatever its number. It is a label: what the button that updates
 * everything writes is `recommended`, which never includes an FWDATA.
 *
 * rescue: the card could not run its firmware. Another FWDATA does not cure that. */
export function rows(fw: FirmwareState | null, component: Component, rescue = false): Row[] {
  const list = candidates(fw).filter((c) => c.image.component === component && c.verdict !== 'incompatible')
  const version = fw?.parts?.find((p) => p.component === component)?.version
  const profile = component === 'fwdata' ? fw?.profile : null
  // Two images may share the version: the one whose hash the card's configuration matches.
  const same = list.filter((c) => c.verdict === 'same')
  const mine = same.find((c) => c.image.sha256 === profile?.sha256) ?? same[0]
  const row = (c: Candidate): Row => ({ version: c.image.version, golden: !!c.image.profile?.golden && (c === mine || c.image.known), vfs: c.image.profile?.vfs, profile: c.image.profile, installed: c === mine, advised: false, image: c })
  const out = list.filter((c) => c !== mine).map(row)
  if (mine) out.unshift(row(mine))
  else if (version) out.unshift({ version, golden: !!profile?.golden, vfs: profile && profile.vfs >= 0 ? profile.vfs : undefined, profile, installed: true, advised: false })
  const newest = out.find((r) => r.image?.recommended && r.image.verdict === 'upgrade')
  const best = out.find((r) => r.golden && (r.installed || !rescue)) ?? newest ?? out.find((r) => r.installed && r.image?.newest && component !== 'fwdata')
  if (best) best.advised = true
  return out
}
