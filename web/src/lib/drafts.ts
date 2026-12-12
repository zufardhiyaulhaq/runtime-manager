// Drafts keep unsaved form state in sessionStorage, so a login in the middle
// of a form does not lose it (D16). A draft holds form state only, never a
// token or other secret.
const PREFIX = 'rm-draft:'

export function saveDraft(path: string, data: unknown): void {
  try {
    sessionStorage.setItem(PREFIX + path, JSON.stringify(data))
  } catch {
    // Storage is full or blocked. The draft is a help, not a must.
  }
}

export function loadDraft(path: string): unknown {
  try {
    const raw = sessionStorage.getItem(PREFIX + path)
    return raw === null ? null : (JSON.parse(raw) as unknown)
  } catch {
    return null
  }
}

export function clearDraft(path: string): void {
  try {
    sessionStorage.removeItem(PREFIX + path)
  } catch {
    // Nothing to do.
  }
}
