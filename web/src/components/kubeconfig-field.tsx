import { useId, useState, type ReactNode } from 'react'
import { NativeSelect } from '@/components/native-select'
import { readKubeconfig, type KubeContext } from '@/lib/kubeconfig'
import { cn } from '@/lib/utils'

// context is the context the user chose. Empty means current-context.
export type KubeconfigValue = { text: string; context: string }

export const EMPTY_KUBECONFIG: KubeconfigValue = { text: '', context: '' }

const MAX_FILE = 1024 * 1024

function pick(v: KubeconfigValue) {
  if (v.text.trim() === '') return { error: '', contexts: [] as KubeContext[], context: null }
  const { error, contexts, current } = readKubeconfig(v.text)
  const context =
    contexts.find((c) => c.name === v.context) ?? contexts.find((c) => c.name === current) ?? null
  return { error, contexts, context }
}

const contextErrors = (c: KubeContext | null, loginUsed: boolean) =>
  c ? [...c.errors, ...(loginUsed ? c.loginErrors : [])] : []

// pickedContext is the context to use. It is null when there is no text, or
// when the text or the context cannot be used. loginUsed is false when only the
// server and the CA are read from it: its login can then be anything.
export function pickedContext(v: KubeconfigValue, loginUsed = true): KubeContext | null {
  const { context } = pick(v)
  return context && contextErrors(context, loginUsed).length === 0 ? context : null
}

// KubeconfigField takes a pasted kubeconfig or a file, and shows what it
// found. The parent keeps the text in its state only: it holds a login.
export function KubeconfigField({
  value,
  onChange,
  hint,
  loginUsed = true,
  disabled,
}: {
  value: KubeconfigValue
  onChange: (v: KubeconfigValue) => void
  hint?: ReactNode
  // See pickedContext.
  loginUsed?: boolean
  disabled?: boolean
}) {
  const id = useId()
  const [fileError, setFileError] = useState('')
  const { error, contexts, context } = pick(value)
  const bad = contextErrors(context, loginUsed)
  const errors = [fileError, error, ...bad].filter((e) => e !== '')
  // A ServiceAccount login gets the CA from the cluster itself.
  const warnings = [
    ...(context?.warnings ?? []),
    ...(!loginUsed && context?.caPem === ''
      ? ['It has no CA. ArgoCD then needs a certificate from a public CA.']
      : []),
  ]

  function setText(text: string) {
    setFileError('')
    onChange({ text, context: '' })
  }

  async function readFile(input: HTMLInputElement) {
    const file = input.files?.[0]
    // The same file can then be chosen again.
    input.value = ''
    if (!file) return
    if (file.size > MAX_FILE) {
      setFileError('This file is larger than 1 MiB.')
      return
    }
    try {
      setText(await file.text())
    } catch {
      setFileError('The browser cannot read this file.')
    }
  }

  return (
    <div className="flex flex-col gap-1.5">
      <label htmlFor={id} className="text-sm font-medium">
        Kubeconfig
      </label>
      <textarea
        id={id}
        value={value.text}
        onChange={(e) => setText(e.target.value)}
        disabled={disabled}
        rows={5}
        placeholder="Paste a kubeconfig here"
        autoComplete="off"
        autoCapitalize="off"
        spellCheck={false}
        aria-invalid={errors.length > 0 || undefined}
        aria-describedby={`${id}-info`}
        className={cn(
          'border-input min-h-24 w-full rounded-md border bg-transparent px-3 py-2 font-mono text-xs shadow-xs',
          'focus-visible:ring-ring/50 focus-visible:border-ring focus-visible:ring-[3px] focus-visible:outline-none',
          'aria-invalid:border-destructive disabled:cursor-not-allowed disabled:opacity-50',
        )}
      />
      <div className="flex items-center gap-2 text-xs">
        <label htmlFor={`${id}-file`} className="font-medium">
          Choose a file
        </label>
        <input
          id={`${id}-file`}
          type="file"
          disabled={disabled}
          onChange={(e) => void readFile(e.target)}
        />
      </div>
      <div id={`${id}-info`} className="flex flex-col gap-1.5">
        {hint && <p className="text-muted-foreground text-xs">{hint}</p>}
        {errors.length > 0 && (
          <div role="alert" className="text-destructive text-sm">
            {errors.map((e) => (
              <p key={e}>{e}</p>
            ))}
          </div>
        )}
        {context && bad.length === 0 && (
          <div role="status" className="text-sm">
            <p>
              Found: server <span className="font-mono">{context.server}</span>,{' '}
              {context.caPem ? 'CA included' : 'no CA'}, user{' '}
              <span className="font-mono">{context.user}</span>
            </p>
            {warnings.map((w) => (
              <p key={w} className="text-amber-800 dark:text-amber-300">
                {w}
              </p>
            ))}
          </div>
        )}
      </div>
      {contexts.length > 1 && (
        <div className="flex flex-col gap-1.5">
          <label htmlFor={`${id}-context`} className="text-sm font-medium">
            Context
          </label>
          <NativeSelect
            id={`${id}-context`}
            value={context?.name ?? ''}
            disabled={disabled}
            onChange={(e) => onChange({ ...value, context: e.target.value })}
          >
            {contexts.map((c) => (
              <option key={c.name} value={c.name}>
                {c.name}
              </option>
            ))}
          </NativeSelect>
          {loginUsed && (
            <p className="text-muted-foreground text-xs">Only this context leaves your browser.</p>
          )}
        </div>
      )}
    </div>
  )
}
