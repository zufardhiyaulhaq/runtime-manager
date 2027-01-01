import { useEffect, useRef, useState, type ReactNode } from 'react'
import { ApiError } from '@/api/errors'
import { Field } from '@/components/cluster-fields'
import { NativeSelect } from '@/components/native-select'
import { Problem } from '@/components/problem'
import { TextField } from '@/components/text-field'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { NAME_PATTERN } from './catalog-dialogs'

// The parts that the dialogs of a catalog source, an inventory and an event webhook share.

const INTERVALS: [number, string][] = [
  [60, '1 minute'],
  [300, '5 minutes'],
  [900, '15 minutes'],
  [3600, '1 hour'],
  [21600, '6 hours'],
  [86400, '1 day'],
]

export const plural = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`

// The server ignores a / at the end of the URL.
export const bareUrl = (u: string) => u.trim().replace(/\/+$/, '')

export function urlOk(text: string, protocols: string[]): boolean {
  try {
    return protocols.includes(new URL(text).protocol)
  } catch {
    return false
  }
}

export const nameBad = (name: string) =>
  name !== '' && (!NAME_PATTERN.test(name) || name.length > 63)

export const isConflict = (error: unknown) => error instanceof ApiError && error.status === 412

// useTest runs one test at a time. A new run, forget and the end of the dialog stop the
// one that runs: the server reads one at a time.
export function useTest<R>() {
  const [test, setTest] = useState<{ result?: R; error?: unknown; running?: boolean }>({})
  const running = useRef<AbortController | null>(null)
  useEffect(() => () => running.current?.abort(), [])
  const forget = () => {
    running.current?.abort()
    running.current = null
    setTest({})
  }
  const run = async (read: (signal: AbortSignal) => Promise<R | undefined>) => {
    forget()
    const mine = new AbortController()
    running.current = mine
    setTest({ running: true })
    try {
      const result = await read(mine.signal)
      if (running.current === mine) setTest({ result })
    } catch (error) {
      if (running.current === mine) setTest({ error })
    }
  }
  return { test, forget, run }
}

export function NameField({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  return (
    <div className="flex flex-col gap-1.5">
      <TextField
        label="Name"
        mono
        value={value}
        onChange={onChange}
        hint="It cannot change later."
      />
      {nameBad(value) && (
        <p className="text-destructive text-sm">Use lower-case letters, digits and -.</p>
      )}
    </div>
  )
}

// TokenFields: stored means that the server has a token that a save would keep. lost
// means that the new URL removes it.
export function TokenFields({
  value,
  stored,
  lost,
  remove,
  what,
  onChange,
}: {
  value: string
  stored: boolean
  lost: boolean
  remove: boolean
  what: string
  onChange: (v: { token: string; removeToken: boolean }) => void
}) {
  const removed = stored && remove
  return (
    <>
      <Field
        label="Token"
        hint={
          lost
            ? 'The URL changed, so the stored token is removed. Enter it again.'
            : stored
              ? 'Leave empty to keep the stored token.'
              : `Only for a private ${what}. It is never shown again.`
        }
      >
        {(id) => (
          <Input
            id={id}
            type="password"
            autoComplete="off"
            spellCheck={false}
            disabled={removed}
            value={removed ? '' : value}
            onChange={(e) => onChange({ token: e.target.value, removeToken: remove })}
          />
        )}
      </Field>
      {stored && (
        <label className="flex items-center gap-2 text-sm">
          <input
            type="checkbox"
            checked={remove}
            onChange={(e) => onChange({ token: '', removeToken: e.target.checked })}
          />
          Remove token
        </label>
      )}
    </>
  )
}

// IntervalField also offers the old interval when it is not in the list.
export function IntervalField({
  value,
  old,
  onChange,
}: {
  value: number
  old: number
  onChange: (v: number) => void
}) {
  const intervals = INTERVALS.some(([s]) => s === old)
    ? INTERVALS
    : [[old, `${old} seconds`] as [number, string], ...INTERVALS]
  return (
    <Field label="Read every">
      {(id) => (
        <NativeSelect id={id} value={value} onChange={(e) => onChange(Number(e.target.value))}>
          {intervals.map(([s, text]) => (
            <option key={s} value={s}>
              {text}
            </option>
          ))}
        </NativeSelect>
      )}
    </Field>
  )
}

export function TestBox({
  disabled,
  running,
  error,
  label = 'Test',
  doing,
  onTest,
  children,
}: {
  disabled: boolean
  running?: boolean
  error?: unknown
  label?: string
  // What the test does, for the time it runs.
  doing: string
  onTest: () => void
  children: ReactNode
}) {
  return (
    <div className="flex flex-col items-start gap-2">
      <Button variant="outline" size="sm" disabled={disabled || running} onClick={onTest}>
        {label}
      </Button>
      <div role="status" className="w-full text-sm">
        {running && `${doing}...`}
        {children}
      </div>
      {error !== undefined && <Problem error={error} />}
    </div>
  )
}

// Gone names what this source or inventory had, and is not in what the test read.
export function Gone({ names }: { names: string[] }) {
  if (names.length === 0) return null
  return (
    <p>
      Not there any more: <span className="font-mono break-words">{names.join(', ')}</span>
    </p>
  )
}

export function SaveError({
  error,
  what,
  onReload,
}: {
  error: unknown
  what: string
  onReload: () => void
}) {
  if (!error) return null
  if (!isConflict(error)) return <Problem error={error} />
  return (
    <div role="alert" className="flex items-center gap-3 text-sm">
      <p className="text-destructive flex-1">
        Someone else changed this {what}. Reload to see the new values.
      </p>
      <Button variant="outline" size="sm" onClick={onReload}>
        Reload
      </Button>
    </div>
  )
}
