type Choice = 'auto' | 'light' | 'dark'

const media = matchMedia('(prefers-color-scheme: dark)')

class Theme {
  choice = $state<Choice>((localStorage.getItem('theme') as Choice | null) ?? 'auto')
  /** What is on screen, whoever chose it. */
  dark = $state(false)
  constructor() {
    this.#paint()
    media.addEventListener('change', () => this.#paint())
  }
  set(c: Choice) {
    this.choice = c
    localStorage.setItem('theme', c)
    this.#paint()
  }
  #paint() {
    this.dark = this.choice === 'dark' || (this.choice === 'auto' && media.matches)
    document.documentElement.dataset.theme = this.dark ? 'dark' : 'light'
  }
}
export const theme = new Theme()
