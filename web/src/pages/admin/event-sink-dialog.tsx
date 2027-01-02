import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { api } from '@/api/client'
import type { components } from '@/api/schema'
import { Field } from '@/components/cluster-fields'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { Problem } from '@/components/problem'
import { TextField } from '@/components/text-field'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { MutationError, RELOAD } from '../cluster-actions'
import { bareUrl, nameBad, NameField, SaveError, TestBox, urlOk, useTest } from './source-parts'

type Sink = components['schemas']['EventSinkStatus']
type Result = components['schemas']['EventSinkTestResult']

// The choices of what a webhook gets. Each one is an event type or the start of one.
const TYPES: [string, string][] = [
  ['operation.failed', 'A change failed'],
  ['operation.', 'Every change'],
  ['cluster.', 'Clusters'],
  ['instance.', 'Health of an addon'],
  ['breaker.', 'Delete breaker'],
  ['orphan.', 'Orphans'],
  ['catalog.', 'Catalog'],
]

const MIN_SECRET = 16

type Form = {
  name: string
  url: string
  // made: the browser made the secret, so the dialog shows it.
  secret: string
  made: boolean
  every: boolean
  types: string[]
}

const EMPTY: Form = { name: '', url: '', secret: '', made: false, every: true, types: [] }

const formOf = (s: Sink): Form => ({
  ...EMPTY,
  name: s.name,
  url: s.url,
  every: s.types.length === 0,
  types: s.types,
})

// makeSecret gives 32 random bytes as hex.
function makeSecret(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(32))
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

const same = (a: string[], b: string[]) => a.length === b.length && a.every((v) => b.includes(v))

// useSink reads one webhook and its ETag when a dialog opens. It reads once, so the
// ETag stays the one of what the user saw.
function useSink(name: string) {
  return useQuery({
    queryKey: ['event-sink', name],
    enabled: name !== '',
    gcTime: 0,
    staleTime: Infinity,
    queryFn: async () => {
      const { data, response } = await api.GET('/v1/event-sinks/{s}', {
        params: { path: { s: name } },
      })
      if (!data) throw new Error(RELOAD)
      return { sink: data, etag: response.headers.get('ETag') ?? '' }
    },
  })
}

// EventSinkDialog adds a webhook, or edits the one with this name.
export function EventSinkDialog({ name = '', onClose }: { name?: string; onClose: () => void }) {
  const edit = name !== ''
  const client = useQueryClient()
  const q = useSink(name)
  const now = q.data?.sink

  // form is null until the user types. Until then the dialog shows what the server
  // gave. The secret is only here, so it goes away with the dialog.
  const [form, setForm] = useState<Form | null>(null)
  const old = now ? formOf(now) : EMPTY
  const f = form ?? old
  const { test, forget: forgetTest, run } = useTest<Result>()
  const setSafe = (patch: Partial<Form>) => setForm({ ...f, ...patch })
  const change = (patch: Partial<Form>) => {
    setSafe(patch)
    forgetTest() // its result is for the old values
  }

  const url = bareUrl(f.url)
  const urlBad = f.url !== '' && !urlOk(url, ['https:', 'http:'])
  const secretBad = f.secret !== '' && f.secret.length < MIN_SECRET
  const sendReady = f.url !== '' && !urlBad && !secretBad && (edit || f.secret !== '')
  const types = f.every ? [] : f.types
  const typesReady = f.every || f.types.length > 0

  const secretPatch = f.secret !== '' ? { secret: f.secret } : {}
  const patch = {
    ...(url !== bareUrl(old.url) ? { url } : {}),
    ...(same(types, old.types) ? {} : { types }),
    ...secretPatch,
  }

  // No variables: TanStack Query keeps them in its cache, and there can be a secret.
  const mutation = useMutation({
    gcTime: 0,
    mutationFn: async () => {
      if (edit) {
        await api.PATCH('/v1/event-sinks/{s}', {
          params: { path: { s: name }, header: { 'If-Match': q.data?.etag ?? '' } },
          body: patch,
        })
        return
      }
      await api.POST('/v1/event-sinks', { body: { name: f.name, url, secret: f.secret, types } })
    },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['event-sinks'] })
      onClose()
    },
  })

  const runTest = () =>
    run(
      async (signal) =>
        (
          await api.POST('/v1/event-sinks:test', {
            signal,
            body: { ...(edit ? { name } : {}), url, ...secretPatch },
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
    ? !!q.data?.etag && !q.isFetching && Object.keys(patch).length > 0 && sendReady && typesReady
    : f.name !== '' && !nameBad(f.name) && sendReady && typesReady

  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={edit ? `Edit ${name}` : 'Add webhook'}
      description={
        edit
          ? 'Events that wait go to the new URL. New types count only for new events.'
          : 'runtime-manager sends a signed message to your service when something happens. It sends only what happens after you add it.'
      }
      confirmLabel={edit ? 'Save' : 'Add'}
      pending={!ready || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {edit && q.error && <Problem error={q.error} onRetry={() => void q.refetch()} />}
      {edit && !now && !q.error && <Skeleton aria-busy="true" className="h-24" />}
      {(!edit || now) && (
        // While Reload reads the webhook again, the fields show the old values. They
        // are locked, so nothing is built from them and sent with the new ETag.
        <fieldset
          disabled={edit && q.isFetching}
          className="m-0 flex min-w-0 flex-col gap-4 border-0 p-0"
        >
          {!edit && <NameField value={f.name} onChange={(v) => setSafe({ name: v })} />}
          <div className="flex flex-col gap-1.5">
            <TextField
              label="URL"
              mono
              value={f.url}
              onChange={(v) => change({ url: v })}
              placeholder="https://hooks.example.com/runtime-manager"
              hint="Each event is one POST to this URL."
            />
            {urlBad && <p className="text-destructive text-sm">Enter a full http or https URL.</p>}
          </div>
          {url.startsWith('http://') && (
            <p role="note" className="text-sm">
              This URL is http, so the events are sent as plain text. Use https when you can.
            </p>
          )}
          <SecretField form={f} edit={edit} bad={secretBad} onChange={change} />
          <TypesField form={f} old={old.types} onChange={setSafe} />
          <TestBox
            label="Send a test event"
            disabled={!sendReady}
            running={test.running}
            error={test.error}
            doing="Sending a test event"
            onTest={() => void runTest()}
          >
            {test.result && `The service answered ${test.result.status}.`}
          </TestBox>
        </fieldset>
      )}
      {edit && now && !q.data?.etag && <p role="alert">{RELOAD}</p>}
      <SaveError error={mutation.error} what="webhook" onReload={reload} />
    </ConfirmDialog>
  )
}

function SecretField({
  form,
  edit,
  bad,
  onChange,
}: {
  form: Form
  edit: boolean
  bad: boolean
  onChange: (v: Partial<Form>) => void
}) {
  // The secret that was copied. A new one is not copied yet.
  const [copied, setCopied] = useState('')
  return (
    <div className="flex flex-col gap-1.5">
      <Field
        label="Secret"
        hint={
          edit
            ? 'Leave empty to keep the stored secret. Your service needs the new one too.'
            : 'It signs each event, so your service knows who sent it. Your service needs the same one.'
        }
      >
        {(id) => (
          <div className="flex gap-2">
            <Input
              id={id}
              type={form.made ? 'text' : 'password'}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              value={form.secret}
              onChange={(e) => onChange({ secret: e.target.value, made: false })}
            />
            <Button
              type="button"
              variant="outline"
              onClick={() => onChange({ secret: makeSecret(), made: true })}
            >
              Make one
            </Button>
          </div>
        )}
      </Field>
      {bad && <p className="text-destructive text-sm">Use at least {MIN_SECRET} characters.</p>}
      {form.made && (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <p role="status">
            {copied === form.secret ? 'Copied.' : 'Copy it now.'} After you save, it is never shown
            again.
          </p>
          {navigator.clipboard && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() =>
                void navigator.clipboard.writeText(form.secret).then(
                  () => setCopied(form.secret),
                  () => setCopied(''), // the text is there to select
                )
              }
            >
              Copy secret
            </Button>
          )}
        </div>
      )}
    </div>
  )
}

function TypesField({
  form,
  old,
  onChange,
}: {
  form: Form
  // What the server has. The API can set a type that is not one of the choices.
  old: string[]
  onChange: (v: Partial<Form>) => void
}) {
  const choices = [
    ...TYPES,
    ...old.filter((t) => !TYPES.some(([v]) => v === t)).map((t): [string, string] => [t, 'Other']),
  ]
  const toggle = (type: string, on: boolean) =>
    onChange({ types: on ? [...form.types, type] : form.types.filter((t) => t !== type) })
  return (
    <fieldset className="m-0 flex min-w-0 flex-col gap-2 border-0 p-0 text-sm">
      <legend className="mb-1.5 font-medium">Send</legend>
      <label className="flex items-center gap-2">
        <input
          type="radio"
          name="send"
          checked={form.every}
          onChange={() => onChange({ every: true })}
        />
        Every event
      </label>
      <label className="flex items-center gap-2">
        <input
          type="radio"
          name="send"
          checked={!form.every}
          onChange={() => onChange({ every: false })}
        />
        Only these
      </label>
      {!form.every && (
        <ul className="ml-6 flex flex-col gap-1.5">
          {choices.map(([type, label]) => (
            <li key={type}>
              <label className="flex flex-wrap items-center gap-x-2">
                <input
                  type="checkbox"
                  checked={form.types.includes(type)}
                  onChange={(e) => toggle(type, e.target.checked)}
                />
                {label}
                <span className="text-muted-foreground font-mono text-xs">{type}</span>
              </label>
            </li>
          ))}
        </ul>
      )}
      {!form.every && form.types.length === 0 && <p>Choose at least one.</p>}
    </fieldset>
  )
}

export function DeleteEventSinkDialog({ sink, onClose }: { sink: Sink; onClose: () => void }) {
  const client = useQueryClient()
  const q = useSink(sink.name)
  const mutation = useMutation({
    mutationFn: async () => {
      await api.DELETE('/v1/event-sinks/{s}', {
        params: { path: { s: sink.name }, header: { 'If-Match': q.data?.etag ?? '' } },
      })
    },
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['event-sinks'] })
      onClose()
    },
  })
  const waiting =
    sink.pending === 0
      ? ''
      : sink.pending === 1
        ? ' 1 event that waits for it is not sent.'
        : ` ${sink.pending} events that wait for it are not sent.`
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={`Delete ${sink.name}`}
      description={
        sink.hidden
          ? 'runtime-manager forgets this webhook and its secret. Nothing else changes: it was not used, because the server config has a sink with the same name.'
          : `runtime-manager sends it no more events, and forgets its secret.${waiting}`
      }
      confirmLabel="Delete webhook"
      destructive
      pending={!q.data?.etag || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {q.error && <Problem error={q.error} onRetry={() => void q.refetch()} />}
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}
