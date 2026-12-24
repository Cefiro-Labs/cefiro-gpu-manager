// Mirrors internal/model/model.go and internal/plan/{plan,engine}.go.
export interface Text { es: string; en: string }

export type Platform = 'proxmox' | 'truenas' | 'unraid' | 'debian' | 'fedora' | 'suse' | 'arch' | 'other'
export type Mode = 'xe' | 'sriov' | 'vfio' | 'none'
export type Component = 'fwcode' | 'fwdata' | 'opromcode' | 'opromdata'

export interface State { version: string; host: HostInfo; gpus: GPU[]; boot: BootState; busy: boolean }

export interface HostInfo {
  hostname: string; kernel: string; platform: Platform; osName: string; cpuVendor: string
  container: boolean; readOnly: boolean; simulated: boolean; problem?: string
  iommu: boolean; lockdown: string; cmdline: string; virtual?: string
}

export interface GPU {
  bdf: string; model: string; maker: string; board: string; chip: string
  vendor: string; device: string; subVendor: string; subDevice: string
  vramBytes: number; tdpWatts: number
  driver: string; override: string; bootVga: boolean; runtime: string; powerControl: string
  iommuGroup: string; groupPeers: string[]
  link: { speed: string; width: number; maxSpeed: string; maxWidth: number }
  pfBar: number; vfWindow: number; rebar: boolean; ats: string; aspm: string
  audio: string; upstream: string; card: string; render: string; renderPath?: string; mei: string
  totalVfs: number; hwTotalVfs: number; numVfs: number; survivability?: string
  /** After the restart, with the FWDATA that Cefiro has written, when it brings more. */
  nextVfs?: number
  sriov: SRIOVState; vfs: VF[]; users: User[]
}

export interface VF {
  n: number; bdf: string; driver: string; override: string; iommuGroup: string; bar: number; render: string
  vram: number; quantumMs: number; timeoutUs: number; label: string; users: User[]
}

export interface User { kind: 'vm' | 'container' | 'process'; id: string; name: string; pid?: number; running: boolean; via: string }

export interface SRIOVState {
  supported: boolean; reason: Text; method: string; canVram: boolean; canSched: boolean
  usableVram: number; estimated: boolean; barFor: number[]
  pfQuantumMs: number; pfTimeoutUs: number; turnsDiffer: boolean
  desired: SRIOVConfig | null; drift: Text[] | null
  /** The saved split was chosen for the next boot, which has not come yet. */
  staged?: boolean
  /** The card is split, and the saved split is another one: the one that «Repartida» would create. */
  other?: boolean
  /** Some partitions were made halfway and do not work: applying makes them all again. */
  broken?: boolean
}
/** noted: Cefiro saved it on its own, and nobody has applied it since. */
export interface SRIOVConfig { vfs: VFConfig[]; hostQuantumMs: number; hostTimeoutUs: number; paceMs?: number; noted?: boolean }
export interface VFConfig { vramMib: number; quantumMs: number; timeoutUs: number; driver: 'vfio-pci' | 'xe' | 'none'; label: string }
export interface Preset { id: string; title: Text; body: Text; note: Text; config: SRIOVConfig }

export interface TuningState {
  available: boolean; reason: Text
  clockMin: Range; clockMax: Range; powerCap: Range; tempLimit: Range
  powerProfile: { supported: boolean; reason: Text; value: string; options: string[] | null }
  fan: FanState
  hold: { supported: boolean; reason: Text; value: number; failing: boolean; min: number; max: number; advised: number }
  desired: TuningConfig | null; drift: Text[] | null
  guide?: { goals: Goal[]; needs: Partial<Record<Control, Need[]>> }
}
export type Control = 'card' | 'hold' | 'power' | 'temp' | 'fan' | 'clock' | 'profile'
export interface Goal { id: string; title: Text; text: Text; config: TuningConfig }
export interface Need {
  id: string; status: 'ok' | 'missing' | 'unknown' | 'warn'; title: Text; detail: Text; more: Text
  commands?: string[]; page?: string; link?: string
}
export interface Range { supported: boolean; reason: Text; value: number; min: number; max: number; default: number; step: number }
export interface FanPoint { tempC: number; percent: number }
export interface FanState {
  supported: boolean; reason: Text; mode: string; points: FanPoint[] | null; maxRpm: number
  guardSupported: boolean; guard: boolean
}
export interface TuningConfig {
  clockMin?: number; clockMax?: number; powerCap?: number; tempLimit?: number
  powerProfile?: string; fanMode?: string; fanCurve?: FanPoint[]; holdTemp?: number
}

export interface FirmwareState {
  bdf: string; available: boolean; reason: Text; writing: boolean; igsc: string; parts: FWPart[] | null
  dataArbSvn: number; minArbSvn: number; noReturn: boolean; imageFirst: boolean; profile: Profile | null; protected: boolean
  fwupd: { installed: boolean; version: string; blocked: boolean }; rare: boolean
  coldBootPending: Component[] | null; restartPending: Component[] | null; hasBackup: boolean; readAt: string; candidates: Candidate[] | null
  presets: FWPreset[]; boardNote: Text; label: string
}
/** A ready-made choice of the four parts. */
export interface FWPreset {
  id: 'flexible' | 'newest' | 'stable'; also?: string[]; recommended: boolean; parts: FWPresetPart[]
  changes: Change[]; problem: Text; sources: Source[]
}
export interface FWPresetPart {
  component: Component; now: string; version: string; vfs: number; golden: boolean; published: string
  status: 'change' | 'same' | 'keep' | 'none' | 'blocked'; why: Text; fix: Text; loss: Text; sha256: string
  /** What has to be written first, to get to this one after a restart. */
  via?: FWPresetPart
}
export interface FWPart { component: Component; version: string; raw: string }
export interface Profile {
  sha256?: string; version: string; vfs: number; vfBarMib: number; tempMin: number; tempMax: number
  powerMinW: number; powerMaxW: number; buildDate: string; golden: boolean; exact: boolean; limitsKnown: boolean
}
export interface Image {
  sha256: string; component: Component; version: string; board: string; devices: string[] | null; chip: string
  size: number; build: string; arbSvn: number; known: boolean; profile?: Profile; sources: string[] | null
  file: string; addedAt: string
  /** It came out after this version of Cefiro, which knows it only for where it came from. */
  late?: boolean
}
export interface Candidate {
  image: Image; verdict: 'upgrade' | 'same' | 'older' | 'sidegrade' | 'incompatible'
  recommended: boolean; newest: boolean; changes: Change[] | null; notices: Notice[] | null
}
/** odd: how many images it has, being newer than this version of Cefiro, that it does not understand. */
export interface Source { id: string; name: string; bytes: number; date: string; notes: Text; golden: boolean; have: boolean; late?: boolean; odd?: number }

export type DownloadMode = 'auto' | 'notify' | 'off'
/** What Cefiro looks for and downloads by itself. */
export interface Downloads {
  mode: DownloadMode; looking: boolean; looks: Look[]; missing: Missing[]; drivers: GuestDriver[]
  vms: { name: string; gpu: string; whole: boolean }[]; system: SystemDrivers
}
export interface Look {
  id: 'lvfs' | 'intel'; on: boolean; status: '' | 'ok' | 'unreachable' | 'refused' | 'failed'; error: Text
  tried: string | null; good: string | null; next: string | null; found: string[]
}
/** Something that suits the machine and is not at hand yet. */
export interface Missing {
  kind: 'firmware.fetch' | 'driver.fetch'; id: string; name: string; bytes: number; golden: boolean; why: Text; notes: Text
  status: 'next' | 'running' | 'waiting' | 'failed' | 'stopped' | 'ask'; say: Text
  /** A failed one will be tried again by itself. */
  again: boolean
  job?: string
}
/** A driver for the Windows VMs, kept to hand it to them. */
export interface GuestDriver {
  id: string; name: string; file: string; bytes: number; notes: Text; have: boolean; for: string[]
  link?: { code: string; until: string }
}
export interface SystemDrivers {
  kernel: string; separate: string; packages: { name: string; installed: string; candidate: string }[]
  newer: boolean; how: Text; commands: string[]
}

export interface BootState {
  supported: boolean; reason: Text; bootloader: string; initramfs: string
  params: KernelParam[] | null; cards: BootCard[] | null; service: ServiceState
  stale: { bdf: string; ids: string; mode: Mode }[] | null
}
export interface KernelParam {
  param: string; title: Text; body: Text; active: boolean; configured: boolean
  advice: 'recommended' | 'optional' | 'avoid' | 'useless'
}
/** ours: it is Cefiro's boot service that splits it, not a script of the person. */
export interface BootCard { bdf: string; now: Mode; next: Mode; ours?: boolean; conflicts: Conflict[] | null; profiles: BootProfile[] }
export interface BootProfile {
  mode: Mode; blocked?: boolean; why: Text; fix: Text; page?: string; needsSplit?: boolean
  options: { param: string; title: Text; on: boolean; set: boolean; why: Text }[]
}
export interface Conflict { file: string; line: string; explain: Text; splits?: boolean; harmless?: boolean }
export interface ServiceState { installed: boolean; enabled: boolean; failed: boolean; outdated: boolean; legacy?: string }

export interface Check {
  id: string; gpu?: string; area: string; status: 'ok' | 'info' | 'warn' | 'fail'
  title: Text; detail: Text; fix: Text; evidence?: string; page?: string
}

export interface Sample {
  t: number; bdf: string; mode: 'live' | 'idle' | 'asleep' | 'off' | 'silent'
  temps: Temp[] | null; fans: { n: number; rpm: number }[] | null
  power: { card: number | null; pkg: number | null; vram: number | null; cap: number | null; pkgSuspect?: boolean }
  gts: GT[] | null; vram: { total: number; used: number; mhz: number | null; gbps: number | null }
  engines: Engine[] | null; funcs: { n: number; engines: Engine[] | null }[] | null
  pcie: { rxMbps: number | null; txMbps: number | null }
  clients: { pid: number; name: string; vram: number; engines: Engine[] | null }[] | null
  hot?: boolean
}
export interface Temp { key: string; c: number; critC?: number; stale?: boolean }
export interface GT { n: number; actMhz: number; reqMhz: number; idlePct: number | null; idle: boolean; throttle: string[] | null }
export interface Engine { class: 'render' | 'compute' | 'copy' | 'decode' | 'enhance'; pct: number }
/** now: the latest reading of each series, whatever the period; null when it is not being measured. */
export interface History { from: number; step: number; series: Record<string, (number | null)[]>; now: Record<string, number | null> }

export type Risk = 'safe' | 'caution' | 'danger' | 'critical'
export interface Notice { code: string; level: 'info' | 'warn' | 'danger' | 'block'; title: Text; body: Text; fix: Text; ack?: boolean }
export interface Change { label: Text; before: Text; after: Text; effect: 'gain' | 'loss' | 'neutral' | 'keep'; note: Text }
export type PowerCycle = 'none' | 'next' | 'reboot' | 'coldboot'
export interface Plan {
  id: string; kind: string; gpu?: string; title: Text; summary: Text; risk: Risk
  notices: Notice[]; changes: Change[]
  steps: { title: Text; commands?: string[]; file?: string; content?: string; noCancel?: boolean }[]
  after: PowerCycle; afterDo: Notice[]; rollback: Text; local?: boolean; phrase?: string; created: string; expires: string
}
export type JobStatus = 'pending' | 'running' | 'done' | 'failed' | 'skipped'
export interface Job {
  id: string; kind: string; gpu?: string; title: Text; status: JobStatus; noCancel: boolean
  /** Nobody asked for it: Cefiro downloads by itself. */
  auto?: boolean
  steps: { title: Text; status: JobStatus; progress: number }[] | null
  log: { time: string; step: number; kind: string; text: string }[] | null
  error?: Text; after: PowerCycle; afterDo: Notice[] | null; started: string; finished?: string
  /** Not from the server: Cefiro lost sight of a firmware write, which may still be going on. */
  loose?: boolean
}

export interface Settings { polling: 'adaptive' | 'always' | 'viewers'; alertTempC: number; downloads?: DownloadMode; intelNews?: boolean }
export interface Config { version: number; settings: Settings; cards: Record<string, unknown> }
export interface Session {
  authenticated: boolean; generated?: boolean; readOnly?: boolean; simulated?: boolean; version?: string; apiToken?: string
}

export type PlanRequest =
  | { kind: 'sriov.apply'; gpu: string; sriov: SRIOVConfig }
  | { kind: 'sriov.disable' | 'firmware.backup'; gpu: string }
  | { kind: 'tuning.apply'; gpu: string; tuning: TuningConfig }
  | { kind: 'firmware.flash'; gpu: string; images: string[] }
  | { kind: 'firmware.fetch' | 'driver.fetch'; source: string }
  | { kind: 'fwupd.guard'; block: boolean }
  | { kind: 'boot.mode'; gpu: string; mode: Mode; params?: Record<string, boolean>; preset?: string }
  | { kind: 'boot.params'; params: Record<string, boolean> }
  | { kind: 'boot.service'; install: boolean }
  | { kind: 'boot.cleanup' }

/** What the system has written about a card. */
export interface Logs {
  rev: string
  /** Nothing new since the one that was asked with. */
  same?: boolean
  lines: LogLine[]
  means: Record<string, LogMeaning>
  sources: LogSource[]
  boots: LogBoot[]
  /** Which starts there are could not be read. It is tried again. */
  unlisted?: boolean
  /** What is worth a look among all the lines, also among those left out. */
  found: LogFinding[]
  /** Different messages written as warnings or errors that nobody has explained. */
  unknown?: number
  /** Changes by Cefiro that went wrong. */
  failed?: number
  /** Without it, some lines are no longer kept, or could not be read. */
  whole: boolean
  /** The end is still to be read. */
  more?: boolean
  /** All of an earlier start has been read, and it does not change. */
  over?: boolean
  cut?: number
}
/** Something that stands out of the lines. */
export interface LogFinding {
  means: string
  level: 'serious' | 'warn'
  count: number
  /** How many more of that kind the kernel says that it left out. */
  unwritten?: number
  last: number
  vfs: number[]
  unsure?: boolean
}
export type LogLevel = 'serious' | 'warn' | 'info' | 'ok'
export interface LogLine {
  t: number
  source: 'kernel' | 'guests' | 'fwupd' | 'cefiro'
  level: LogLevel
  topic: string
  text: string
  vf?: number
  count?: number
  last?: number
  means?: string
  /** It does not say which device or machine it is about. */
  unsure?: boolean
  own?: Text
}
export interface LogMeaning {
  text: Text
  do: Text
  harmless?: boolean
  page?: string
}
export interface LogSource {
  id: LogLine['source']
  command?: string
  reason: Text
}
export interface LogBoot {
  n: number
  first: number
  last: number
}
