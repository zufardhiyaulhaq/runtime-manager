// Drafts keep unsaved form state in sessionStorage, so a login in the middle
// of a form does not lose it (D16). A draft never holds a token of the session.
// But it holds what the user typed and copies of the values of the instance, and
// these can have a password. So it stays in this tab, and a sign out clears it.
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

// clearDrafts removes every draft of this tab. It is for a sign out by hand, and
// not for a session that expired: a draft must be there after the next login.
export function clearDrafts(): void {
  try {
    for (const key of Object.keys(sessionStorage)) {
      if (key.startsWith(PREFIX)) sessionStorage.removeItem(key)
    }
  } catch {
    // Nothing to do.
  }
}
