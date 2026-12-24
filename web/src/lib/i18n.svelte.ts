import type { Text } from './types'

export type Lang = 'es' | 'en'

function initial(): Lang {
  const saved = localStorage.getItem('lang')
  if (saved === 'es' || saved === 'en') return saved
  return navigator.language.toLowerCase().startsWith('es') ? 'es' : 'en'
}

class Language {
  value = $state<Lang>(initial())
  set(l: Lang) {
    this.value = l
    localStorage.setItem('lang', l)
    document.documentElement.lang = l
  }
}
export const lang = new Language()
document.documentElement.lang = lang.value

/** Picks the text of the current language. */
export const t = (es: string, en: string) => (lang.value === 'es' ? es : en)
/** The same, for texts that come from the server. */
export const tx = (x: Text | null | undefined) => (x ? t(x.es, x.en) : '')
