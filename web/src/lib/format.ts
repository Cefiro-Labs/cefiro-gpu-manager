import { lang, t } from './i18n.svelte'
import type { Component, Engine, Mode, Notice, PowerCycle } from './types'

const locale = () => (lang.value === 'es' ? 'es-ES' : 'en-GB')

export function num(v: number, digits = 0, least = digits): string {
  // Halves go where the server sends them: a size is the same here and in its plan.
  return v.toLocaleString(locale(), { minimumFractionDigits: least, maximumFractionDigits: digits, useGrouping: 'always' as never, roundingMode: 'halfEven' })
}

/** Bytes in the units that the plans use. */
export function gb(bytes: number): string {
  if (bytes < 0) return '–'
  const g = bytes / 2 ** 30
  if (g >= 1) return `${num(g, Number.isInteger(g) ? 0 : g < 10 ? 2 : 1)} GiB`
  return `${num(bytes / 2 ** 20)} MiB`
}
/** "a, b y c" */
export const listed = (all: string[]) => new Intl.ListFormat(lang.value, { type: 'conjunction' }).format(all)
/** A size that somebody chose, so without zeros at the end. */
export const mib = (m: number) => (m >= 1024 ? `${num(m / 1024, m < 10240 ? 2 : 1, 0)} GiB` : `${num(m)} MiB`)

export function size(bytes: number): string {
  return bytes >= 1e6 ? `${num(bytes / 1e6)} MB` : `${num(bytes / 1e3)} kB`
}

export function when(iso: string): string {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) || d.getFullYear() < 2000 ? '–' : d.toLocaleString(locale(), { dateStyle: 'medium', timeStyle: 'short' })
}
export const day = (iso: string) => {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleDateString(locale(), { dateStyle: 'medium', timeZone: 'UTC' })
}

export const componentName = (c: Component) =>
  ({
    fwcode: t('Firmware principal', 'Main firmware'),
    fwdata: t('Datos de configuración', 'Configuration data'),
    opromcode: t('Arranque de vídeo (código)', 'Boot display (code)'),
    opromdata: t('Arranque de vídeo (datos)', 'Boot display (data)'),
  })[c]

export const componentTech = (c: Component) => ({ fwcode: 'FW code', fwdata: 'FWDATA', opromcode: 'OPROM code', opromdata: 'OPROM data' })[c]

export const modeName = (m: Mode) =>
  ({
    xe: t('Entera en el host', 'Whole on the host'),
    sriov: t('Repartida para varias VM', 'Split for several VMs'),
    vfio: t('Entera para una VM', 'Whole for one VM'),
    none: t('Apartada', 'Set aside'),
  })[m]

export const engineName = (c: Engine['class']) =>
  ({
    render: t('Gráficos 3D', '3D graphics'),
    compute: t('Cálculo', 'Compute'),
    copy: t('Copia', 'Copy'),
    decode: t('Vídeo', 'Video'),
    enhance: t('Mejora de vídeo', 'Video enhance'),
  })[c]

/** The engine that does most of the work, said next to how much it is. */
export const mostly = (c: Engine['class']) => {
  const name = engineName(c)
  const inside = name.charAt(0).toLowerCase() + name.slice(1)
  return t(`sobre todo, ${inside}`, `mostly ${inside}`)
}

export const tempName = (k: string) =>
  ({
    pkg: 'GPU',
    vram: 'VRAM',
    mctrl: t('Controlador de memoria', 'Memory controller'),
    pcie: 'PCIe',
  })[k] ?? (k.startsWith('vram_ch_') ? `VRAM ${Number(k.slice(8)) + 1}` : k.toUpperCase().replace('_', ' '))

export const afterName = (a: PowerCycle) =>
  ({
    none: t('Se aplica al momento', 'Takes effect at once'),
    next: t('Se notará en el próximo arranque', 'It will show at the next boot'),
    reboot: t('Necesita reiniciar', 'Needs a reboot'),
    coldboot: t('Necesita apagar y cortar la corriente', 'Needs a power-off with the power cut'),
  })[a]

/** As the menu calls it. */
export const pageName = (p: string) =>
  ({
    overview: t('Resumen', 'Overview'),
    monitor: t('Monitor', 'Monitor'),
    partitions: t('Particiones', 'Partitions'),
    firmware: 'Firmware',
    boot: t('Arranque', 'Boot'),
    tuning: t('Rendimiento', 'Performance'),
    downloads: t('Descargas', 'Downloads'),
    doctor: t('Diagnóstico', 'Diagnostics'),
    settings: t('Historial y ajustes', 'History and settings'),
    'monitor/logs': t('Registros', 'Logs'),
  })[p] ?? p

/** The address of a page that the server names. */
export const pageOf = (p: string) => ({ sriov: 'partitions', logs: 'monitor/logs' })[p] ?? p

/** Notices that only give the reason behind what their title already says. The rest say what
    it costs, what to do or what is not known, and are read whole without asking. */
const asides = ['adopted', 'fan-guard', 'fwdata-kept', 'have', 'inexact', 'large', 'nothing', 'others-kept', 'staged', 'turns-differ', 'unsupported', 'vram-estimate']
export const isAside = (n: Notice) => n.level === 'info' && !n.ack && asides.includes(n.code)
