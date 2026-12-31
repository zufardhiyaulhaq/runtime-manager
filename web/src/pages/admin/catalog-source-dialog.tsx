import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { api } from '@/api/client'
import { ApiError } from '@/api/errors'
import type { components } from '@/api/schema'
import { Field } from '@/components/cluster-fields'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { NativeSelect } from '@/components/native-select'
import { Problem } from '@/components/problem'
import { TextField } from '@/components/text-field'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { MutationError, RELOAD } from '../cluster-actions'
import { NAME_PATTERN } from './catalog-dialogs'

type Source = components['schemas']['CatalogSourceStatus']
type Result = components['schemas']['CatalogSourceTestResult']
type Type = 'git' | 'http'

const INTERVALS: [number, string][] = [
  [60, '1 minute'],
  [300, '5 minutes'],
  [900, '15 minutes'],
  [3600, '1 hour'],
  [21600, '6 hours'],
  [86400, '1 day'],
]

type Form = {
  name: string
  type: Type
  url: string
  branch: string
  path: string
  interval: number
  token: string
  removeToken: boolean
}

const EMPTY: Form = {
  name: '',
  type: 'git',
  url: '',
  branch: 'main',
  path: '',
  interval: 300,
  token: '',
  removeToken: false,
}

const formOf = (s: Source): Form => ({
  ...EMPTY,
  name: s.name,
  type: s.type as Type,
  url: s.url,
  branch: s.branch,
  path: s.path,
  interval: s.interval_seconds,
})

// The server ignores a / at the end of the URL and around the folder.
const bareUrl = (u: string) => u.trim().replace(/\/+$/, '')
const barePath = (p: string) => p.trim().replace(/^\/+|\/+$/g, '')

function urlOk(type: Type, text: string): boolean {
  try {
    const { protocol } = new URL(text)
    return protocol === 'https:' || (type === 'http' && protocol === 'http:')
  } catch {
    return false
  }
}

// useSource reads one source and its ETag when a dialog opens. It reads once, so
// the ETag stays the one of what the user saw.
function useSource(name: string) {
  return useQuery({
    queryKey: ['catalog-source', name],
    enabled: name !== '',
    gcTime: 0,
    staleTime: Infinity,
    queryFn: async () => {
      const { data, response } = await api.GET('/v1/catalog-sources/{s}', {
        params: { path: { s: name } },
      })
      if (!data) throw new Error(RELOAD)
      return { source: data, etag: response.headers.get('ETag') ?? '' }
    },
  })
}

// SourceDialog adds a catalog source, or edits the one with this name.
export function SourceDialog({ name = '', onClose }: { name?: string; onClose: () => void }) {
  const edit = name !== ''
  const client = useQueryClient()
  const q = useSource(name)
  const now = q.data?.source

  // form is null until the user types. Until then the dialog shows what the
  // server gave. The token is only here, so it goes away with the dialog.
  const [form, setForm] = useState<Form | null>(null)
  const old = now ? formOf(now) : EMPTY
  const f = form ?? old
  const [test, setTest] = useState<{ result?: Result; error?: unknown; running?: boolean }>({})
  const running = useRef<AbortController | null>(null)
  const forgetTest = () => {
    running.current?.abort()
    running.current = null
    setTest({})
  }
  // The server reads one source at a time, so a closed dialog must not keep it.
  useEffect(() => () => running.current?.abort(), [])
  const change = (patch: Partial<Form>) => {
    setForm({ ...f, ...patch })
    forgetTest() // its result is for the old values
  }

  const git = f.type === 'git'
  const url = bareUrl(f.url)
  const branch = f.branch.trim() || 'main'
  const path = barePath(f.path)
  const token = f.token.trim()
  const newUrl = edit && url !== bareUrl(old.url)
  const moved = edit && (newUrl || (git && (branch !== old.branch || path !== old.path)))
  const stored = now?.has_token === true && !newUrl
  const removeToken = stored && f.removeToken
  const nameBad = !edit && f.name !== '' && (!NAME_PATTERN.test(f.name) || f.name.length > 63)
  const urlBad = f.url !== '' && !urlOk(f.type, url)
  const urlReady = f.url !== '' && !urlBad
  const plainToken = url.startsWith('http://') && (token !== '' || (stored && !removeToken))

  const patch = {
    ...(newUrl ? { url } : {}),
    ...(git && branch !== old.branch ? { branch } : {}),
    ...(git && path !== old.path ? { path } : {}),
    ...(f.interval !== old.interval ? { interval_seconds: f.interval } : {}),
    ...(removeToken ? { token: '' } : token !== '' ? { token } : {}),
  }

  const mutation = useMutation({
    mutationFn: async () => {
      if (edit) {
        await api.PATCH('/v1/catalog-sources/{s}', {
          params: { path: { s: name }, header: { 'If-Match': q.data?.etag ?? '' } },
          body: patch,
        })
        return
      }
      await api.POST('/v1/catalog-sources', {
        body: {
          name: f.name,
          type: f.type,
          url,
          ...(git ? { branch, path } : {}),
          interval_seconds: f.interval,
          ...(token !== '' ? { token } : {}),
        },
      })
    },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['catalog-sources'] })
      onClose()
    },
  })

  const runTest = async () => {
    forgetTest()
    const mine = new AbortController()
    running.current = mine
    setTest({ running: true })
    try {
      const { data } = await api.POST('/v1/catalog-sources:test', {
        signal: mine.signal,
        body: {
          ...(edit ? { name } : {}),
          type: f.type,
          url,
          ...(git ? { branch, path } : {}),
          ...(removeToken ? { token: '' } : token !== '' ? { token } : {}),
        },
      })
      if (running.current === mine) setTest({ result: data })
    } catch (error) {
      if (running.current === mine) setTest({ error })
    }
  }

  const reload = () => {
    setForm(null)
    forgetTest()
    mutation.reset()
    void q.refetch()
  }

  const ready = edit
    ? !!q.data?.etag && !q.isFetching && Object.keys(patch).length > 0 && urlReady
    : f.name !== '' && !nameBad && urlReady
  const conflict = mutation.error instanceof ApiError && mutation.error.status === 412
  const intervals = INTERVALS.some(([s]) => s === old.interval)
    ? INTERVALS
    : [[old.interval, `${old.interval} seconds`] as [number, string], ...INTERVALS]

  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={edit ? `Edit ${name}` : 'Add catalog source'}
      description={
        edit
          ? 'runtime-manager reads the source again after you save.'
          : 'A git repo or an HTTP service with a list of addons. runtime-manager reads it and adds them to the catalog. It installs nothing.'
      }
      confirmLabel={edit ? 'Save' : 'Add'}
      pending={!ready || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {edit && q.error && <Problem error={q.error} onRetry={() => void q.refetch()} />}
      {edit && !now && !q.error && <Skeleton aria-busy="true" className="h-24" />}
      {(!edit || now) && (
        // While Reload reads the source again, the fields show the old values.
        // They are locked, so nothing is built from them and sent with the new
        // ETag.
        <fieldset
          disabled={edit && q.isFetching}
          className="m-0 flex min-w-0 flex-col gap-4 border-0 p-0"
        >
          {!edit && (
            <>
              <div className="flex flex-col gap-1.5">
                <TextField
                  label="Name"
                  mono
                  value={f.name}
                  onChange={(v) => change({ name: v })}
                  hint="It cannot change later."
                />
                {nameBad && (
                  <p className="text-destructive text-sm">Use lower-case letters, digits and -.</p>
                )}
              </div>
              <fieldset className="m-0 flex flex-wrap gap-4 border-0 p-0">
                <legend className="mb-1.5 text-sm font-medium">Type</legend>
                {(['git', 'http'] as const).map((t) => (
                  <label key={t} className="flex items-center gap-2 text-sm">
                    <input
                      type="radio"
                      name="type"
                      checked={f.type === t}
                      onChange={() => change({ type: t })}
                    />
                    {t === 'git' ? 'Git' : 'HTTP'}
                  </label>
                ))}
              </fieldset>
            </>
          )}
          <div className="flex flex-col gap-1.5">
            <TextField
              label="URL"
              mono
              value={f.url}
              onChange={(v) => change({ url: v })}
              placeholder={
                git ? 'https://github.com/you/catalog.git' : 'https://catalog.example.com'
              }
              hint={
                git
                  ? 'The https URL of the repo.'
                  : 'The base URL of the service. runtime-manager adds /catalog to it.'
              }
            />
            {urlBad && (
              <p className="text-destructive text-sm">
                {git ? 'Enter a full https URL.' : 'Enter a full http or https URL.'}
              </p>
            )}
          </div>
          {git && (
            <div className="grid gap-4 sm:grid-cols-2">
              <TextField
                label="Branch"
                mono
                value={f.branch}
                onChange={(v) => change({ branch: v })}
                hint="Empty means main."
              />
              <TextField
                label="Folder"
                mono
                value={f.path}
                onChange={(v) => change({ path: v })}
                hint="The folder that holds addons/. Empty is the root of the repo."
              />
            </div>
          )}
          <Field
            label="Token"
            hint={
              newUrl && now?.has_token
                ? 'The URL changed, so the stored token is removed. Enter it again.'
                : stored
                  ? 'Leave empty to keep the stored token.'
                  : 'Only for a private source. It is never shown again.'
            }
          >
            {(id) => (
              <Input
                id={id}
                type="password"
                autoComplete="off"
                spellCheck={false}
                disabled={removeToken}
                value={removeToken ? '' : f.token}
                onChange={(e) => change({ token: e.target.value })}
              />
            )}
          </Field>
          {stored && (
            <label className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={f.removeToken}
                onChange={(e) => change({ removeToken: e.target.checked, token: '' })}
              />
              Remove token
            </label>
          )}
          {plainToken && (
            <p role="note" className="text-sm">
              This URL is http, so the token is sent as plain text. Use https when you can.
            </p>
          )}
          <Field label="Read every">
            {(id) => (
              <NativeSelect
                id={id}
                value={f.interval}
                onChange={(e) => setForm({ ...f, interval: Number(e.target.value) })}
              >
                {intervals.map(([s, text]) => (
                  <option key={s} value={s}>
                    {text}
                  </option>
                ))}
              </NativeSelect>
            )}
          </Field>
          {moved && (
            <p role="note" className="text-sm">
              Addons of this source that are not in the new place keep running, but nobody can
              install them. Test shows their names.
            </p>
          )}
          <div className="flex flex-col items-start gap-2">
            <Button
              variant="outline"
              size="sm"
              disabled={!urlReady || test.running}
              onClick={() => void runTest()}
            >
              Test
            </Button>
            <div role="status" className="w-full text-sm">
              {test.running && 'Reading the source...'}
              {test.result && <TestResult result={test.result} />}
            </div>
            {test.error !== undefined && <Problem error={test.error} />}
          </div>
        </fieldset>
      )}
      {edit && now && !q.data?.etag && <p role="alert">{RELOAD}</p>}
      {conflict ? (
        <div role="alert" className="flex items-center gap-3 text-sm">
          <p className="text-destructive flex-1">
            Someone else changed this source. Reload to see the new values.
          </p>
          <Button variant="outline" size="sm" onClick={reload}>
            Reload
          </Button>
        </div>
      ) : (
        mutation.error && <Problem error={mutation.error} />
      )}
    </ConfirmDialog>
  )
}

const plural = (n: number, one: string) => `${n} ${one}${n === 1 ? '' : 's'}`

function TestResult({ result }: { result: Result }) {
  const bad = result.addons.filter((a) => a.error !== '').length
  return (
    <div className="flex flex-col gap-2">
      <p>
        {plural(result.addons.length, 'addon')} found
        {bad > 0 && `, ${bad} with an error`}
      </p>
      {result.addons.length > 0 && (
        // A long list scrolls, so it takes the focus of the keyboard.
        <ul
          aria-label="Addons found"
          tabIndex={0}
          className="flex max-h-48 flex-col gap-1 overflow-y-auto rounded-md border p-2 text-xs"
        >
          {result.addons.map((a) => (
            <li key={a.name} className="flex flex-wrap gap-x-3">
              <span className="font-mono font-medium break-all">{a.name}</span>
              {a.error !== '' ? (
                <span className="text-destructive break-words">{a.error}</span>
              ) : (
                <span className="text-muted-foreground">{plural(a.versions, 'version')}</span>
              )}
            </li>
          ))}
        </ul>
      )}
      {result.gone.length > 0 && (
        <p>
          Not there any more:{' '}
          <span className="font-mono break-words">{result.gone.join(', ')}</span>
        </p>
      )}
    </div>
  )
}

export function DeleteSourceDialog({
  name,
  hidden = false,
  onClose,
}: {
  name: string
  hidden?: boolean
  onClose: () => void
}) {
  const client = useQueryClient()
  const q = useSource(name)
  const mutation = useMutation({
    mutationFn: async () => {
      await api.DELETE('/v1/catalog-sources/{s}', {
        params: { path: { s: name }, header: { 'If-Match': q.data?.etag ?? '' } },
      })
    },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['catalog-sources'] })
      onClose()
    },
  })
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Delete ${name}`}
      description={
        hidden
          ? 'runtime-manager forgets this source and its token. Nothing else changes: it was not used, and the addons come from the source with the same name in the server config.'
          : 'runtime-manager forgets this source and its token. The addons stay in the catalog and keep running. You can then edit them in the UI.'
      }
      confirmLabel="Delete source"
      destructive
      pending={!q.data?.etag || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {q.error && <Problem error={q.error} onRetry={() => void q.refetch()} />}
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}
