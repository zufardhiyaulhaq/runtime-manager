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

type Inventory = components['schemas']['InventoryStatus']
type Result = components['schemas']['InventoryTestResult']

type Form = { name: string; url: string; interval: number; token: string; removeToken: boolean }

const EMPTY: Form = { name: '', url: '', interval: 3600, token: '', removeToken: false }

const formOf = (i: Inventory): Form => ({
  ...EMPTY,
  name: i.name,
  url: i.url,
  interval: i.interval_seconds,
})

// useInventory reads one inventory and its ETag when a dialog opens. It reads once, so
// the ETag stays the one of what the user saw.
function useInventory(name: string) {
  return useQuery({
    queryKey: ['inventory', name],
    enabled: name !== '',
    gcTime: 0,
    staleTime: Infinity,
    queryFn: async () => {
      const { data, response } = await api.GET('/v1/inventories/{i}', {
        params: { path: { i: name } },
      })
      if (!data) throw new Error(RELOAD)
      return { inventory: data, etag: response.headers.get('ETag') ?? '' }
    },
  })
}

// InventoryDialog adds an inventory, or edits the one with this name.
export function InventoryDialog({ name = '', onClose }: { name?: string; onClose: () => void }) {
  const edit = name !== ''
  const client = useQueryClient()
  const q = useInventory(name)
  const now = q.data?.inventory

  // form is null until the user types. Until then the dialog shows what the server
  // gave. The token is only here, so it goes away with the dialog.
  const [form, setForm] = useState<Form | null>(null)
  const old = now ? formOf(now) : EMPTY
  const f = form ?? old
  const { test, forget: forgetTest, run } = useTest<Result>()
  const change = (patch: Partial<Form>) => {
    setForm({ ...f, ...patch })
    forgetTest() // its result is for the old values
  }

  const url = bareUrl(f.url)
  const token = f.token.trim()
  const newUrl = edit && url !== bareUrl(old.url)
  const stored = now?.has_token === true && !newUrl
  const removeToken = stored && f.removeToken
  const urlBad = f.url !== '' && !urlOk(url, ['https:', 'http:'])
  const urlReady = f.url !== '' && !urlBad

  const tokenPatch = removeToken ? { token: '' } : token !== '' ? { token } : {}
  const patch = {
    ...(newUrl ? { url } : {}),
    ...(f.interval !== old.interval ? { interval_seconds: f.interval } : {}),
    ...tokenPatch,
  }

  // No variables: TanStack Query keeps them in its cache, and there can be a token.
  const mutation = useMutation({
    gcTime: 0,
    mutationFn: async () => {
      if (edit) {
        await api.PATCH('/v1/inventories/{i}', {
          params: { path: { i: name }, header: { 'If-Match': q.data?.etag ?? '' } },
          body: patch,
        })
        return
      }
      await api.POST('/v1/inventories', {
        body: { name: f.name, url, interval_seconds: f.interval, ...tokenPatch },
      })
    },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['inventories'] })
      onClose()
    },
  })

  const runTest = () =>
    run(
      async (signal) =>
        (
          await api.POST('/v1/inventories:test', {
            signal,
            body: { ...(edit ? { name } : {}), url, ...tokenPatch },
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
      title={edit ? `Edit ${name}` : 'Add inventory'}
      description={
        edit
          ? 'runtime-manager reads the inventory again after you save.'
          : 'An HTTP service with a list of your clusters. You can then pick a cluster from it when you onboard one. It onboards nothing by itself.'
      }
      confirmLabel={edit ? 'Save' : 'Add'}
      pending={!ready || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {edit && q.error && <Problem error={q.error} onRetry={() => void q.refetch()} />}
      {edit && !now && !q.error && <Skeleton aria-busy="true" className="h-24" />}
      {(!edit || now) && (
        // While Reload reads the inventory again, the fields show the old values. They
        // are locked, so nothing is built from them and sent with the new ETag.
        <fieldset
          disabled={edit && q.isFetching}
          className="m-0 flex min-w-0 flex-col gap-4 border-0 p-0"
        >
          {!edit && <NameField value={f.name} onChange={(v) => change({ name: v })} />}
          <div className="flex flex-col gap-1.5">
            <TextField
              label="URL"
              mono
              value={f.url}
              onChange={(v) => change({ url: v })}
              placeholder="https://clusters.example.com"
              hint="The base URL of the service. runtime-manager adds /clusters to it."
            />
            {urlBad && <p className="text-destructive text-sm">Enter a full http or https URL.</p>}
          </div>
          <TokenFields
            value={f.token}
            stored={stored}
            lost={newUrl && now?.has_token === true}
            remove={f.removeToken}
            what="inventory"
            onChange={change}
          />
          {url.startsWith('http://') && (
            <p role="note" className="text-sm">
              This URL is http, so the token and the kubeconfigs are sent as plain text. Use https
              when you can.
            </p>
          )}
          <IntervalField
            value={f.interval}
            old={old.interval}
            onChange={(interval) => setForm({ ...f, interval })}
          />
          {newUrl && (
            <p role="note" className="text-sm">
              Clusters of this inventory that are not at the new URL are then marked missing.
              Nothing is deleted. Test shows their names.
            </p>
          )}
          <TestBox
            disabled={!urlReady}
            running={test.running}
            error={test.error}
            doing="Reading the inventory"
            onTest={() => void runTest()}
          >
            {test.result && <TestResult result={test.result} />}
          </TestBox>
        </fieldset>
      )}
      {edit && now && !q.data?.etag && <p role="alert">{RELOAD}</p>}
      <SaveError error={mutation.error} what="inventory" onReload={reload} />
    </ConfirmDialog>
  )
}

function TestResult({ result }: { result: Result }) {
  const bad = result.errors.length
  return (
    <div className="flex flex-col gap-2">
      <p>
        {plural(result.clusters, 'cluster')}, {result.with_kubeconfig} with a kubeconfig
        {bad > 0 && `, ${bad} with an error`}
      </p>
      {bad > 0 && (
        // A long list scrolls, so it takes the focus of the keyboard.
        <ul
          aria-label="Clusters with an error"
          tabIndex={0}
          className="flex max-h-48 flex-col gap-1 overflow-y-auto rounded-md border p-2 text-xs"
        >
          {result.errors.map((e) => (
            <li key={e.name} className="flex flex-wrap gap-x-3">
              <span className="font-mono font-medium break-all">{e.name}</span>
              <span className="text-destructive break-words">{e.error}</span>
            </li>
          ))}
        </ul>
      )}
      <Gone names={result.gone} />
    </div>
  )
}

export function DeleteInventoryDialog({
  name,
  clusters,
  hidden = false,
  onClose,
}: {
  name: string
  // How many clusters use it.
  clusters: number
  hidden?: boolean
  onClose: () => void
}) {
  const client = useQueryClient()
  const q = useInventory(name)
  const mutation = useMutation({
    mutationFn: async () => {
      await api.DELETE('/v1/inventories/{i}', {
        params: { path: { i: name }, header: { 'If-Match': q.data?.etag ?? '' } },
      })
    },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['inventories'] })
      onClose()
    },
  })
  const stay =
    clusters === 1
      ? '1 cluster uses it. It stays as it is and keeps its labels'
      : `${clusters} clusters use it. They stay as they are and keep their labels`
  const use =
    clusters === 0
      ? 'No cluster uses it.'
      : `${stay}, but nothing updates these any more. runtime-manager also cannot get a kubeconfig from it any more: an offboard then leaves its ServiceAccount on the cluster.`
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Delete ${name}`}
      description={`runtime-manager forgets this inventory and its token. ${
        hidden
          ? 'Nothing else changes: it was not used, because the server config has an inventory with the same name.'
          : use
      }`}
      confirmLabel="Delete inventory"
      destructive
      pending={!q.data?.etag || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {q.error && <Problem error={q.error} onRetry={() => void q.refetch()} />}
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}
