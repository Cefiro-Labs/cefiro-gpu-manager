import { t } from './i18n.svelte'
import type { Text } from './types'

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly text: Text,
    readonly retryAfter = 0,
  ) {
    super(text.en)
  }
}

export function errorText(e: unknown): string {
  if (e instanceof ApiError) return t(e.text.es, e.text.en)
  return e instanceof Error ? e.message : String(e)
}

/** What lets this browser change things. The cookie alone is not enough, because
 * browsers also send it to the other web services on the same address. */
export const hasToken = () => !!localStorage.getItem('token')
export function keepToken(v?: string) {
  if (v) localStorage.setItem('token', v)
  else localStorage.removeItem('token')
}

let expired = () => {}
/** Sets what to do when the server no longer accepts this session. */
export const onExpired = (f: () => void) => (expired = f)

let answered = () => {}
/** Sets what to do when the server answers, whatever it says: there is a connection. */
export const onAnswer = (f: () => void) => (answered = f)

export async function api<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = {}
  const token = localStorage.getItem('token')
  if (method !== 'GET' && token) headers['X-Cefiro-GPU-Manager-Token'] = token
  if (body !== undefined && !(body instanceof Blob)) {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify(body)
  }
  let r: Response
  try {
    r = await fetch('/api/' + path, { method, headers, body: body as BodyInit | undefined })
  } catch {
    throw new ApiError(0, {
      es: 'No hay conexión con Cefiro. ¿Se ha reiniciado el host o el contenedor?',
      en: 'Cefiro cannot be reached. Has the host or the container restarted?',
    })
  }
  answered()
  if (r.status === 204) return undefined as T
  const text = await r.text()
  let v: unknown
  try {
    v = JSON.parse(text)
  } catch {
    v = undefined
  }
  if (r.status === 401 && path !== 'login') expired()
  if (!r.ok) {
    const e = v as { error?: Text; retryAfter?: number } | undefined
    throw new ApiError(r.status, e?.error ?? { es: `Error ${r.status}`, en: `Error ${r.status}` }, e?.retryAfter)
  }
  return v as T
}
export const get = <T>(path: string) => api<T>('GET', path)
export const post = <T = void>(path: string, body: unknown = {}) => api<T>('POST', path, body)
