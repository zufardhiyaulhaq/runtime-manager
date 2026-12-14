import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useId, useMemo, useState, type ReactNode } from 'react'
import { useLocation, useNavigate, useParams, useSearchParams } from 'react-router'
import { api } from '@/api/client'
import { ApiError } from '@/api/errors'
import type { components } from '@/api/schema'
import { useMe } from '@/api/session'
import { NativeSelect } from '@/components/native-select'
import { PageHeader, type Crumb } from '@/components/page-header'
import { PreviewPanel } from '@/components/preview-panel'
import { Problem } from '@/components/problem'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import {
  formProblem,
  hasSchema,
  parseYamlMap,
  toYaml,
  ValuesForm,
  YamlBox,
} from '@/components/values-form'
import { clearDraft, loadDraft, saveDraft } from '@/lib/drafts'
import { can } from '@/lib/roles'
import { schemaHints } from '@/lib/schema-validator'
import { applyValues, diffValues, isMap, mergeValues, same, type Values } from '@/lib/values-diff'
import { MutationError, RELOAD } from './cluster-actions'
import Forbidden from './forbidden'

type Addon = components['schemas']['Addon']
type AddonVersion = components['schemas']['AddonVersion']
type Instance = components['schemas']['Instance']
type Preview = components['schemas']['Preview']
type InstancePut = components['schemas']['InstancePut']

const NAME_PATTERN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
// The server takes a write only on these versions, for a new instance and
// for an existing one.
const INSTALLABLE = new Set(['available', 'default'])
const EMPTY: Values = {}
const MAX_PAGES = 20
// The base waits this long after the last key press in the name box.
const NAME_WAIT_MS = 400

const validName = (n: string) => n.length <= 63 && NAME_PATTERN.test(n)
const installable = (v: AddonVersion) => INSTALLABLE.has(v.status ?? 'available')

const opHref = (id: string) => `/operations/${encodeURIComponent(id)}`

// A draft keeps form state only, never a token (D16). etag is the rv of the
// instance the edits were made on (not a secret), so a restored draft can
// tell that the instance changed since.
type Draft = {
  addon: string
  version: string
  name: string | null
  diff: Values
  freeform: string
  etag?: string
}

function isDraft(v: unknown): v is Draft {
  return (
    isMap(v) &&
    typeof v.addon === 'string' &&
    typeof v.version === 'string' &&
    (v.name === null || typeof v.name === 'string') &&
    isMap(v.diff) &&
    typeof v.freeform === 'string' &&
    (v.etag === undefined || typeof v.etag === 'string')
  )
}

type Page<T> = { items?: T[]; next_cursor?: string } | undefined

// allPages reads every page of a list. Addons and versions are short lists.
async function allPages<T>(get: (cursor?: string) => Promise<Page<T>>): Promise<T[]> {
  const out: T[] = []
  let cursor: string | undefined
  for (let i = 0; i < MAX_PAGES; i++) {
    const page = await get(cursor)
    out.push(...(page?.items ?? []))
    cursor = page?.next_cursor || undefined
    if (!cursor) break
  }
  return out
}

// Install is the page for /clusters/:c/install (a new instance) and for
// /clusters/:c/instances/:n (an existing one: upgrade or change values).
export default function Install() {
  const { c = '', n } = useParams()
  const { data: me, isPending } = useMe()
  const crumbs: Crumb[] = [
    { label: 'Clusters', to: '/clusters' },
    { label: c, to: `/clusters/${encodeURIComponent(c)}` },
    { label: n ?? 'Install' },
  ]
  if (isPending) {
    return (
      <>
        <PageHeader breadcrumb={crumbs} title={n ?? 'Install'} />
        <Skeleton aria-busy="true" className="h-40" />
      </>
    )
  }
  if (n === undefined) {
    if (!can(me, 'write')) return <Forbidden />
    return (
      <>
        <PageHeader
          breadcrumb={crumbs}
          title="Install"
          subtitle="Install an addon on this cluster."
        />
        <Editor cluster={c} canWrite isAdmin={can(me, 'admin')} />
      </>
    )
  }
  return (
    <Existing
      cluster={c}
      name={n}
      crumbs={crumbs}
      canWrite={can(me, 'write')}
      isAdmin={can(me, 'admin')}
    />
  )
}

function Existing({
  cluster,
  name,
  crumbs,
  canWrite,
  isAdmin,
}: {
  cluster: string
  name: string
  crumbs: Crumb[]
  canWrite: boolean
  isAdmin: boolean
}) {
  const q = useQuery({
    queryKey: ['instance', cluster, name],
    queryFn: async () => {
      const { data, response } = await api.GET('/v1/clusters/{c}/instances/{n}', {
        params: { path: { c: cluster, n: name } },
      })
      return { instance: data ?? {}, etag: response.headers.get('ETag') ?? undefined }
    },
    staleTime: Infinity,
  })
  if (q.error) {
    return (
      <>
        <PageHeader breadcrumb={crumbs} title={name} />
        <Problem error={q.error} onRetry={() => void q.refetch()} />
      </>
    )
  }
  if (!q.data) {
    return (
      <>
        <PageHeader breadcrumb={crumbs} title={name} />
        <Skeleton aria-busy="true" className="h-40" />
      </>
    )
  }
  const { instance, etag } = q.data
  const warnings = instance.warnings ?? []
  return (
    <>
      <PageHeader
        breadcrumb={crumbs}
        title={name}
        subtitle={
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <StatusBadge value={instance.state ?? ''} />
            {instance.health && <StatusBadge value={instance.health} kind="health" />}
            <span>
              Addon <span className="font-mono">{instance.addon}</span>
            </span>
            <span>
              Namespace <span className="font-mono">{instance.namespace}</span>
            </span>
          </span>
        }
      />
      <div className="mb-6 flex flex-col gap-2 empty:hidden">
        {instance.last_error && <Problem error={new Error(instance.last_error)} />}
        {warnings.length > 0 && (
          <ul aria-label="Instance warnings" className="list-disc pl-5 text-sm">
            {warnings.map((w, i) => (
              <li key={i}>{w}</li>
            ))}
          </ul>
        )}
        {canWrite && !etag && <p role="alert">{RELOAD}</p>}
      </div>
      <Editor
        cluster={cluster}
        instanceName={name}
        instance={instance}
        etag={etag}
        canWrite={canWrite}
        isAdmin={isAdmin}
      />
    </>
  )
}

function Field({
  label,
  hint,
  children,
}: {
  label: string
  hint?: ReactNode
  children: (id: string) => ReactNode
}) {
  const id = useId()
  return (
    <div className="flex flex-col gap-1.5">
      <label htmlFor={id} className="text-sm font-medium">
        {label}
      </label>
      {children(id)}
      {hint && <p className="text-muted-foreground text-xs">{hint}</p>}
    </div>
  )
}

// VersionPicker shows each version with its status badge (D14).
// A version the server refuses (only the current one is shown) cannot be picked.
function VersionPicker({
  versions,
  value,
  current,
  onChange,
}: {
  versions: AddonVersion[]
  value: string
  current?: string
  onChange: (v: string) => void
}) {
  const label = useId()
  const group = useId()
  return (
    <div className="flex flex-col gap-1.5">
      <p id={label} className="text-sm font-medium">
        Version
      </p>
      <div
        role="radiogroup"
        aria-labelledby={label}
        className="flex max-h-64 flex-col gap-1 overflow-y-auto rounded-md border p-2"
      >
        {versions.map((v) => (
          <label
            key={v.version}
            className="hover:bg-muted/50 flex items-center gap-2 rounded px-2 py-1 text-sm"
          >
            <input
              type="radio"
              name={group}
              value={v.version}
              checked={value === v.version}
              disabled={!installable(v)}
              onChange={() => onChange(v.version)}
            />
            <span className="font-mono">{v.version}</span>
            <StatusBadge value={v.status ?? 'available'} kind="version" />
            {current === v.version && (
              <span className="text-muted-foreground text-xs font-medium">Current</span>
            )}
          </label>
        ))}
      </div>
    </div>
  )
}

// shownVersions hides the versions the server refuses, except the one in use.
function shownVersions(all: AddonVersion[], current?: string): AddonVersion[] {
  const out = all.filter((v) => installable(v) || v.version === current)
  if (current && !out.some((v) => v.version === current)) {
    out.unshift({ version: current, status: 'missing' } as AddonVersion)
  }
  return out
}

// nullPaths lists the keys that values sends as null (removed), as a.b.c.
function nullPaths(values: Values, prefix = ''): string[] {
  const out: string[] = []
  for (const [k, v] of Object.entries(values)) {
    const path = prefix ? `${prefix}.${k}` : k
    if (v === null) out.push(path)
    else if (isMap(v)) out.push(...nullPaths(v, path))
  }
  return out
}

const SHOW_REMOVED = 5

function removalText(paths: string[]): string {
  const n = paths.length
  const list = paths.slice(0, SHOW_REMOVED).join(', ')
  const more = n > SHOW_REMOVED ? ', …' : ''
  return `This removes ${n} ${n === 1 ? 'key' : 'keys'}: ${list}${more}`
}

// uninstalledEtag reads the row a new install would write. An uninstalled
// instance keeps its row (desired false), and the server installs over it
// only with that row's rv in If-Match. A live instance with the name is
// refused here, with a clear text.
async function uninstalledEtag(cluster: string, name: string): Promise<string | undefined> {
  let row: Instance | undefined
  let etag: string | undefined
  try {
    const { data, response } = await api.GET('/v1/clusters/{c}/instances/{n}', {
      params: { path: { c: cluster, n: name } },
    })
    row = data
    etag = response.headers.get('ETag') ?? undefined
  } catch (err) {
    if (err instanceof ApiError && err.status === 404) return undefined
    throw err
  }
  if (row?.desired === true) {
    throw new Error(
      `An instance named ${name} already exists on this cluster. Open it to change it.`,
    )
  }
  return row?.desired === false ? etag : undefined
}

function defaultVersion(versions: AddonVersion[]): AddonVersion | undefined {
  return versions.find((v) => v.status === 'default') ?? versions[0]
}

function Editor({
  cluster,
  instanceName,
  instance,
  etag,
  canWrite,
  isAdmin,
}: {
  cluster: string
  instanceName?: string
  instance?: Instance
  etag?: string
  canWrite: boolean
  isAdmin: boolean
}) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const { pathname } = useLocation()
  const existing = instance !== undefined
  const existingValues = instance?.values ?? EMPTY
  const valuesTitle = useId()

  // A link can name the addon of a new instance. A draft of another addon is older
  // than the link, because pickAddon takes the name out of the address.
  const [params, setParams] = useSearchParams()
  const [linked] = useState(existing ? '' : (params.get('addon') ?? ''))

  // The draft is read once, when the page opens.
  const [draft] = useState<Draft | null>(() => {
    if (!canWrite) return null
    const d = loadDraft(pathname)
    if (!isDraft(d)) return null
    if (instance && d.addon !== instance.addon) return null
    if (linked && d.addon !== linked) return null
    return d
  })
  const [addonName, setAddonName] = useState(instance?.addon ?? draft?.addon ?? linked)
  const [version, setVersion] = useState(draft?.version ?? instance?.version ?? '')
  const [name, setName] = useState<string | null>(draft?.name ?? null)
  // baseTyped is the typed name the base uses: the last valid one, after
  // the user stops typing.
  const [baseTyped, setBaseTyped] = useState<string | null>(() =>
    draft?.name && validName(draft.name) ? draft.name : null,
  )
  const [freeform, setFreeform] = useState(draft?.freeform ?? '')
  const [dirty, setDirty] = useState(false)
  const [nothing, setNothing] = useState(false)

  // formData is what the form shows; formBase is the base it was built on.
  // pending holds edits that wait for the first base: the draft, or the
  // instance's own values.
  const [formData, setFormData] = useState<Values | null>(null)
  const [formBase, setFormBase] = useState<Values | null>(null)
  const [pending, setPending] = useState<Values>(() => draft?.diff ?? existingValues)
  const [formGen, setFormGen] = useState(0)
  const [broken, setBroken] = useState(-1)
  const [fallbackText, setFallbackText] = useState<string | null>(null)
  // seenEtag is the rv the edits were made on. A restored draft brings its
  // own. When it differs from the instance's rv now, the user must look at
  // the notice before we send the new rv.
  const [seenEtag, setSeenEtag] = useState(draft?.etag ?? etag)

  const addons = useQuery({
    queryKey: ['install-addons'],
    enabled: !existing,
    queryFn: () =>
      allPages<Addon>(async (cursor) => {
        const { data } = await api.GET('/v1/addons', {
          params: { query: cursor ? { cursor } : {} },
        })
        return data
      }),
  })
  const addonQ = useQuery({
    queryKey: ['addon', addonName],
    enabled: existing && addonName !== '',
    queryFn: async () => {
      const { data } = await api.GET('/v1/addons/{a}', { params: { path: { a: addonName } } })
      return data
    },
  })
  const addon = existing ? addonQ.data : (addons.data ?? []).find((a) => a.name === addonName)

  const versionsQ = useQuery({
    queryKey: ['addon-versions', addonName],
    enabled: addonName !== '',
    queryFn: () =>
      allPages<AddonVersion>(async (cursor) => {
        const { data } = await api.GET('/v1/addons/{a}/versions', {
          params: { path: { a: addonName }, query: cursor ? { cursor } : {} },
        })
        return data
      }),
  })
  const versions = useMemo(
    () => shownVersions(versionsQ.data ?? [], instance?.version),
    [versionsQ.data, instance?.version],
  )
  const choices = useMemo(() => versions.filter(installable), [versions])
  // current is the version the instance runs now. If the server refuses it,
  // the editor starts on the default version instead.
  const current = versions.find((v) => v.version === instance?.version)
  const stuck = current !== undefined && !installable(current)
  const chosen = canWrite
    ? (choices.find((v) => v.version === version) ?? defaultVersion(choices))
    : current
  const chosenVersion = chosen?.version ?? ''
  // shownVersion gives the schema for the values on the page.
  const shownVersion = chosen ?? current
  const schema: unknown = shownVersion?.values_schema
  const namespace = instance ? (instance.namespace ?? '') : (addon?.target_namespace ?? '')
  const target = instanceName ?? name ?? addonName

  // The server reads the row with the instance name, so the base must use
  // the name the user typed: another instance may have the addon name. Wait
  // until the user stops typing, and skip names the server would refuse.
  useEffect(() => {
    if (name === baseTyped || (name !== null && !validName(name))) return
    const t = setTimeout(() => setBaseTyped(name), NAME_WAIT_MS)
    return () => clearTimeout(t)
  }, [name, baseTyped])
  const baseName = instanceName ?? baseTyped ?? addonName

  // The base is what the catalog gives this cluster: a preview with no values (D10).
  const baseQ = useQuery({
    queryKey: ['instance-base', cluster, baseName, addonName, chosenVersion, namespace],
    enabled: canWrite && addon !== undefined && chosenVersion !== '',
    staleTime: Infinity,
    queryFn: async () => {
      const { data } = await api.POST('/v1/clusters/{c}/instances/{n}:preview', {
        params: { path: { c: cluster, n: baseName } },
        body: { addon: addonName, version: chosenVersion, namespace, values: {} },
      })
      return (data?.values ?? {}) as Values
    },
  })

  // A new base (the first one, or another version's) rebuilds the form and
  // keeps the user's edits and the pinned instance values on top of it.
  const base = baseQ.data
  if (base && base !== formBase) {
    const carry = formData && formBase ? diffValues(formBase, formData, existingValues) : pending
    setFormBase(base)
    setFormData(applyValues(base, carry))
    setFormGen((g) => g + 1)
    setFallbackText(null)
  }

  // The form is ready once a base came. Until then an existing instance
  // shows its values read-only when no base can come: the base failed, or no
  // version takes changes.
  const editing = canWrite && formData !== null
  const readOnly = existing && (!canWrite || (formData === null && (baseQ.isError || !chosen)))
  const shown = editing ? formData : readOnly ? existingValues : null
  const usable = hasSchema(schema)
  const problem = useMemo(() => (hasSchema(schema) ? formProblem(schema) : ''), [schema])
  const fallback = !usable || problem !== '' || broken === formGen

  const showFreeform = canWrite && (addon?.allow_freeform_values === true || isAdmin)
  const free = useMemo(() => parseYamlMap(freeform), [freeform])
  const fallbackError = useMemo(() => {
    if (fallbackText === null) return ''
    // An empty box would remove every value and every pin. Make it a choice.
    if (fallbackText.trim() === '') return 'Write {} to remove every value.'
    return parseYamlMap(fallbackText).error
  }, [fallbackText])
  const yamlBad = (showFreeform && free.error !== '') || fallbackError !== ''

  const diff = useMemo(
    () => (formData && formBase ? diffValues(formBase, formData, existingValues) : null),
    [formData, formBase, existingValues],
  )
  const body = useMemo<InstancePut | null>(() => {
    if (!diff) return null
    const values = showFreeform && free.value ? mergeValues(diff, free.value) : diff
    return { addon: addonName, version: chosenVersion, namespace, values }
  }, [diff, showFreeform, free.value, addonName, chosenVersion, namespace])
  const removed = useMemo(() => (body?.values ? nullPaths(body.values) : []), [body])

  // Schema errors are hints (D11). They check the final values.
  const hints = useMemo(() => {
    if (!usable || !shown) return []
    const all = showFreeform && free.value ? applyValues(shown, free.value) : shown
    return schemaHints(schema as object, all)
  }, [usable, schema, shown, showFreeform, free.value])

  // Save the draft after each change, but not before the user changed something.
  useEffect(() => {
    if (!dirty) return
    const d: Draft = {
      addon: addonName,
      version: chosenVersion,
      name,
      diff: diff ?? pending,
      freeform,
      etag: seenEtag,
    }
    saveDraft(pathname, d)
  }, [dirty, pathname, addonName, chosenVersion, name, diff, pending, freeform, seenEtag])

  const preview = useMutation({
    mutationFn: async (b: InstancePut) => {
      const { data } = await api.POST('/v1/clusters/{c}/instances/{n}:preview', {
        params: { path: { c: cluster, n: target } },
        body: b,
      })
      return { preview: (data ?? {}) as Preview, sent: b }
    },
  })

  const put = useMutation({
    mutationFn: async (b: InstancePut) => {
      // An existing instance sends the rv it was read with. A new one has no
      // rv, unless an uninstalled instance with the name left its row.
      const ifMatch = existing ? etag : await uninstalledEtag(cluster, target)
      const { data } = await api.PUT('/v1/clusters/{c}/instances/{n}', {
        params: {
          path: { c: cluster, n: target },
          header: ifMatch ? { 'If-Match': ifMatch } : {},
        },
        body: b,
      })
      // 200/201 give { instance, operation }; 202 (waits for approval) gives
      // the waiting Operation. operation is null when nothing changed.
      return data?.operation?.id ?? ''
    },
    onSuccess: async (id) => {
      clearDraft(pathname)
      setDirty(false)
      // The write changed the instance and its rv. Drop the cached copy, so
      // the next visit reads it again (new version, new rv).
      const key = ['instance', cluster, target]
      if (id) {
        qc.removeQueries({ queryKey: key })
        void navigate(opHref(id))
        return
      }
      setNothing(true)
      await qc.invalidateQueries({ queryKey: key })
    },
  })

  function edited() {
    setDirty(true)
    setNothing(false)
  }

  function pickAddon(a: string) {
    if (params.has('addon')) setParams({}, { replace: true })
    setAddonName(a)
    setVersion('')
    setFormData(null)
    setFormBase(null)
    setPending(EMPTY)
    setFallbackText(null)
    preview.reset()
    edited()
  }

  function changeValues(v: Values) {
    if (formData && same(v, formData)) return
    setFormData(v)
    edited()
  }

  function changeFallback(text: string) {
    setFallbackText(text)
    const parsed = text.trim() === '' ? null : parseYamlMap(text).value
    if (parsed) setFormData(parsed)
    edited()
  }

  // discardDraft drops the draft and shows the instance as it is now.
  function discardDraft() {
    clearDraft(pathname)
    setDirty(false)
    setNothing(false)
    setVersion(instance?.version ?? '')
    setName(null)
    setFreeform('')
    setFormData(null)
    setFormBase(null)
    setPending(existingValues)
    setFallbackText(null)
    setSeenEtag(etag)
    preview.reset()
    put.reset()
  }

  if (!existing && addons.error) {
    return <Problem error={addons.error} onRetry={() => void addons.refetch()} />
  }
  if (!existing && addons.isPending) return <Skeleton aria-busy="true" className="h-40" />

  const nameShown = name ?? addonName
  const nameBad = nameShown !== '' && !validName(nameShown)
  const busy = put.isPending || preview.isPending
  // The instance changed after the edits began (a draft made on an older rv).
  const changed = existing && etag !== undefined && seenEtag !== etag
  const blocked =
    body === null ||
    baseQ.isPending ||
    baseQ.isFetching ||
    baseQ.isError ||
    yamlBad ||
    target === '' ||
    (existing && !etag) ||
    changed ||
    busy
  const last = preview.data
  const stale = last !== undefined && body !== null && !same(last.sent, body)

  return (
    <div className="flex flex-col gap-6">
      {!existing && (
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Addon">
            {(id) => (
              <NativeSelect id={id} value={addonName} onChange={(e) => pickAddon(e.target.value)}>
                <option value="">Choose an addon</option>
                {(addons.data ?? []).map((a) => (
                  <option key={a.name} value={a.name}>
                    {a.name}
                  </option>
                ))}
              </NativeSelect>
            )}
          </Field>
          <Field
            label="Name"
            hint={
              nameBad
                ? 'Use lowercase letters, digits and dashes. Start and end with a letter or digit. Max 63 characters.'
                : 'The instance name. It is the addon name unless you change it.'
            }
          >
            {(id) => (
              <Input
                id={id}
                value={nameShown}
                onChange={(e) => {
                  setName(e.target.value)
                  edited()
                }}
                autoComplete="off"
                aria-invalid={nameBad}
                className="font-mono"
              />
            )}
          </Field>
          {addon && (
            <p className="text-muted-foreground text-sm sm:col-span-2">
              Namespace <span className="font-mono">{namespace}</span>
            </p>
          )}
        </div>
      )}

      {addonName !== '' && (
        <div className="flex flex-col gap-2">
          {versionsQ.error && (
            <Problem error={versionsQ.error} onRetry={() => void versionsQ.refetch()} />
          )}
          {versionsQ.isPending && <Skeleton aria-busy="true" className="h-24" />}
          {versionsQ.data &&
            (canWrite ? (
              <VersionPicker
                versions={versions}
                value={chosenVersion}
                current={instance?.version}
                onChange={(v) => {
                  setVersion(v)
                  edited()
                }}
              />
            ) : (
              <dl className="grid grid-cols-[max-content_1fr] gap-x-4 text-sm">
                <dt className="font-medium">Version</dt>
                <dd className="flex items-center gap-2">
                  <span className="font-mono">{instance?.version}</span>
                  {chosen?.status && <StatusBadge value={chosen.status} kind="version" />}
                </dd>
              </dl>
            ))}
          {canWrite && versionsQ.data && (stuck || choices.length === 0) && (
            <p
              role="status"
              className="self-start rounded-md bg-amber-50 px-3 py-2 text-sm text-amber-900 ring-1 ring-amber-600/25 ring-inset dark:bg-amber-500/10 dark:text-amber-200"
            >
              {stuck && instance?.version ? `Version ${instance.version} takes no changes. ` : ''}
              {choices.length > 0
                ? 'Pick a version to change values.'
                : 'No version of this addon takes changes now.'}
            </p>
          )}
        </div>
      )}

      {shownVersion && (
        <section aria-labelledby={valuesTitle} className="flex flex-col gap-4">
          <h2 id={valuesTitle} className="text-lg font-semibold">
            Values
          </h2>
          {canWrite && baseQ.error && (
            <Problem error={baseQ.error} onRetry={() => void baseQ.refetch()} />
          )}
          {shown === null && !baseQ.error && <Skeleton aria-busy="true" className="h-32" />}
          {shown !== null &&
            (fallback ? (
              <>
                <p className="text-muted-foreground text-sm">
                  {usable
                    ? 'This schema cannot be shown as a form.'
                    : 'This version has no values schema.'}
                </p>
                <YamlBox
                  label="Values (YAML)"
                  value={fallbackText ?? toYaml(shown)}
                  error={fallbackError}
                  onChange={changeFallback}
                  disabled={!editing}
                />
              </>
            ) : (
              <ValuesForm
                key={formGen}
                schema={schema as object}
                value={shown}
                onChange={changeValues}
                onBroken={() => setBroken(formGen)}
                disabled={!editing}
              />
            ))}

          {hints.length > 0 && (
            <div className="rounded-md border border-dashed p-3 text-sm">
              <p className="font-medium">Schema hints</p>
              <ul className="mt-1 flex flex-col gap-0.5">
                {hints.map((h, i) => (
                  <li key={i} className="font-mono text-xs">
                    {h}
                  </li>
                ))}
              </ul>
              <p className="text-muted-foreground mt-2 text-xs">
                These are hints only. The server checks the values when you send them.
              </p>
            </div>
          )}

          {showFreeform && (
            <YamlBox
              label="Free-form values (YAML)"
              hint="Merged on top of the form values when you send. Keys outside the schema are allowed here."
              value={freeform}
              error={free.error}
              onChange={(t) => {
                setFreeform(t)
                edited()
              }}
            />
          )}

          {preview.error && <MutationError error={preview.error} />}
          {put.error && <MutationError error={put.error} />}
          {nothing && <p role="status">Nothing changed.</p>}
          {changed && (
            <div
              role="alert"
              className="flex flex-col gap-2 rounded-md bg-amber-50 p-3 text-sm text-amber-900 ring-1 ring-amber-600/25 ring-inset dark:bg-amber-500/10 dark:text-amber-200"
            >
              <p>
                This instance changed since you started editing. Check your changes, or discard the
                draft.
              </p>
              <div className="flex gap-2">
                <Button type="button" size="sm" variant="outline" onClick={() => setSeenEtag(etag)}>
                  Keep my changes
                </Button>
                <Button type="button" size="sm" variant="outline" onClick={discardDraft}>
                  Discard draft
                </Button>
              </div>
            </div>
          )}
          {canWrite && removed.length > 0 && (
            <p
              role="status"
              className="self-start rounded-md bg-amber-50 px-3 py-2 text-sm text-amber-900 ring-1 ring-amber-600/25 ring-inset dark:bg-amber-500/10 dark:text-amber-200"
            >
              {removalText(removed)}
            </p>
          )}

          {canWrite && (
            <div className="flex gap-2">
              <Button
                type="button"
                variant="outline"
                disabled={blocked}
                onClick={() => {
                  if (!body) return
                  put.reset()
                  preview.mutate(body)
                }}
              >
                Preview
              </Button>
              <Button
                type="button"
                disabled={blocked}
                onClick={() => {
                  if (!body) return
                  preview.reset()
                  put.mutate(body)
                }}
              >
                {existing ? 'Update' : 'Install'}
              </Button>
              {busy && (
                <span role="status" className="text-muted-foreground self-center text-sm">
                  Sending…
                </span>
              )}
            </div>
          )}
        </section>
      )}

      {last && <PreviewPanel preview={last.preview} stale={stale} />}
    </div>
  )
}
