// The server puts this JSON into <meta name="rm-config"> when it serves the
// page. In dev (Vite) the placeholder is not replaced, so we use defaults.
export type RuntimeConfig = { login: boolean; version: string }

const fallback: RuntimeConfig = { login: false, version: 'dev' }

export function readConfig(): RuntimeConfig {
  const raw = document.querySelector('meta[name="rm-config"]')?.getAttribute('content')
  if (!raw) return fallback
  try {
    const v: unknown = JSON.parse(raw)
    if (typeof v !== 'object' || v === null || Array.isArray(v)) return fallback
    const o = v as Record<string, unknown>
    return {
      login: o.login === true,
      version: typeof o.version === 'string' && o.version !== '' ? o.version : fallback.version,
    }
  } catch {
    return fallback
  }
}
