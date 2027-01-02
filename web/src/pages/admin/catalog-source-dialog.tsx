import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { api } from '@/api/client'
import type { components } from '@/api/schema'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { Problem } from '@/components/problem'
import { TextField } from '@/components/text-field'
import { Skeleton } from '@/components/ui/skeleton'
import { MutationError, RELOAD } from '../cluster-actions'
import {
  bareUrl,
  Gone,
  IntervalField,
  nameBad,
  NameField,
  plural,
  SaveError,
  TestBox,
  TokenFields,
  urlOk,
  useTest,
} from './source-parts'

type Source = components['schemas']['CatalogSourceStatus']
type Result = components['schemas']['CatalogSourceTestResult']
type Type = 'git' | 'http'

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

// The server ignores a / around the folder.
const barePath = (p: string) => p.trim().replace(/^\/+|\/+$/g, '')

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
  const { test, forget: forgetTest, run } = useTest<Result>()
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
  const urlBad = f.url !== '' && !urlOk(url, git ? ['https:'] : ['https:', 'http:'])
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
    gcTime: 0,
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

  const runTest = () =>
    run(
      async (signal) =>
        (
          await api.POST('/v1/catalog-sources:test', {
            signal,
            body: {
              ...(edit ? { name } : {}),
              type: f.type,
              url,
              ...(git ? { branch, path } : {}),
              ...(removeToken ? { token: '' } : token !== '' ? { token } : {}),
            },
          })
        ).data,
    )

  const reload = () => {
    setForm(null)
    forgetTest()
    mutation.reset()
    void q.refetch()
  }

  const ready = edit
    ? !!q.data?.etag && !q.isFetching && Object.keys(patch).length > 0 && urlReady
    : f.name !== '' && !nameBad(f.name) && urlReady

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
              <NameField value={f.name} onChange={(v) => change({ name: v })} />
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
          <TokenFields
            value={f.token}
            stored={stored}
            lost={newUrl && now?.has_token === true}
            remove={f.removeToken}
            what="source"
            onChange={change}
          />
          {plainToken && (
            <p role="note" className="text-sm">
              This URL is http, so the token is sent as plain text. Use https when you can.
            </p>
          )}
          <IntervalField
            value={f.interval}
            old={old.interval}
            onChange={(interval) => setForm({ ...f, interval })}
          />
          {moved && (
            <p role="note" className="text-sm">
              Addons of this source that are not in the new place keep running, but nobody can
              install them. Test shows their names.
            </p>
          )}
          <TestBox
            disabled={!urlReady}
            running={test.running}
            error={test.error}
            doing="Reading the source"
            onTest={() => void runTest()}
          >
            {test.result && <TestResult result={test.result} />}
          </TestBox>
        </fieldset>
      )}
      {edit && now && !q.data?.etag && <p role="alert">{RELOAD}</p>}
      <SaveError error={mutation.error} what="source" onReload={reload} />
    </ConfirmDialog>
  )
}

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
      <Gone names={result.gone} />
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
