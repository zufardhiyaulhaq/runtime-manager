import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { useLocation, useNavigate, useParams, useSearchParams } from 'react-router'
import { api } from '@/api/client'
import { ApiError } from '@/api/errors'
import { POLL_MS, usePollInterval } from '@/api/polling'
import type { components } from '@/api/schema'
import { useMe } from '@/api/session'
import { NativeSelect } from '@/components/native-select'
import { PageHeader, type Crumb } from '@/components/page-header'
import { PreviewPanel } from '@/components/preview-panel'
import { Problem } from '@/components/problem'
import { healthOf, StatusBadge } from '@/components/status-badge'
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
import {
  changedPaths,
  conflictsOf,
  isCopy,
  rebase,
  type Conflict,
  type Copy,
} from '@/lib/instance-merge'
import { can } from '@/lib/roles'
import { hasMissing, isMasked, schemaErrors, schemaHints } from '@/lib/schema-validator'
import { AMBER, cn } from '@/lib/utils'
import { applyValues, diffValues, isMap, mergeValues, same, type Values } from '@/lib/values-diff'
import { isOlder, newestVersion, sortVersions } from '@/lib/versions'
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
const versionOf = (v: AddonVersion) => v.version ?? ''
const installable = (v: AddonVersion) => INSTALLABLE.has(v.status ?? 'available')

// rvOf reads the rv from an ETag such as "5".
const rvOf = (etag?: string) => Number((etag ?? '').replace(/^W\/|"/g, ''))

const opHref = (id: string) => `/operations/${encodeURIComponent(id)}`

// A Pin is a copy of the instance with its ETag.
type Pin = { etag?: string; copy: Copy }

// A draft keeps form state only, never a token (D16). etag is the rv of the
// instance the user saw last (not a secret), so a restored draft can tell that
// the instance changed since. seen is that instance, and pin is the one that
// diff was made on.
type Draft = {
  addon: string
  version: string
  name: string | null
  diff: Values
  freeform: string
  etag?: string
  seen?: Copy
  pin?: Pin
}

function isDraft(v: unknown): v is Draft {
  return (
    isMap(v) &&
    typeof v.addon === 'string' &&
    typeof v.version === 'string' &&
    (v.name === null || typeof v.name === 'string') &&
    isMap(v.diff) &&
    typeof v.freeform === 'string' &&
    (v.etag === undefined || typeof v.etag === 'string') &&
    (v.seen === undefined || isCopy(v.seen)) &&
    (v.pin === undefined || (isMap(v.pin) && isCopy(v.pin.copy)))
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
  const qc = useQueryClient()
  const interval = usePollInterval()
  const [reloaded, setReloaded] = useState<string>()
  const read = async () => {
    const { data, response } = await api.GET('/v1/clusters/{c}/instances/{n}', {
      params: { path: { c: cluster, n: name } },
    })
    return { instance: data ?? {}, etag: response.headers.get('ETag') ?? undefined }
  }
  // q is the copy that the editor works on, with its rv. It changes only when
  // the user reloads it, so a save never overwrites a change the user did not
  // see. Each visit reads it again.
  const key = ['instance', cluster, name]
  const q = useQuery({ queryKey: key, queryFn: read, staleTime: Infinity, gcTime: 0 })
  // live follows the instance, for the state on the page and for the note that
  // it changed. Nothing of it goes to the editor by itself.
  const live = useQuery({
    queryKey: [...key, 'live'],
    queryFn: read,
    enabled: q.data !== undefined,
    initialData: q.data,
    initialDataUpdatedAt: q.dataUpdatedAt,
    staleTime: POLL_MS,
    gcTime: 0,
    refetchInterval: interval,
    refetchIntervalInBackground: false,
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
  const now = live.data?.instance ?? instance
  const health = healthOf(now)
  const warnings = now.warnings ?? []
  return (
    <>
      <PageHeader
        breadcrumb={crumbs}
        title={name}
        subtitle={
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <StatusBadge value={now.state ?? ''} />
            {health && <StatusBadge value={health} kind="health" />}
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
        {live.error && <Problem error={live.error} onRetry={() => void live.refetch()} />}
        {now.last_error && <Problem error={new Error(now.last_error)} />}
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
        key={instance.addon}
        cluster={cluster}
        instanceName={name}
        instance={instance}
        etag={etag}
        live={live.data}
        reloaded={reloaded}
        onReload={() => {
          setReloaded(live.data?.etag)
          qc.setQueryData(key, live.data)
        }}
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
// The newest is first.
function shownVersions(all: AddonVersion[], current?: string): AddonVersion[] {
  const out = all.filter((v) => installable(v) || v.version === current)
  if (current && !out.some((v) => v.version === current)) {
    out.push({ version: current, status: 'missing' } as AddonVersion)
  }
  return sortVersions(out, versionOf)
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

// startVersion is the version the page starts on. A new install gets the
// default version, or else the newest one. An instance stays on its version
// (current). When that one takes no changes, it moves only to the default
// version: without a default, the user must pick.
function startVersion(choices: AddonVersion[], current?: string): AddonVersion | undefined {
  const preferred = choices.find((v) => v.status === 'default')
  if (current === undefined) return preferred ?? newestVersion(choices, versionOf)
  return choices.find((v) => v.version === current) ?? preferred
}

function copyOf(i?: Instance): Copy {
  return {
    values: i?.values ?? EMPTY,
    version: i?.version ?? '',
    namespace: i?.namespace ?? '',
    desired: i?.desired !== false,
  }
}

// News is what changed on the server between 2 copies of the instance.
type News = { facts: string[]; paths: string[][] }

function newsOf(before: Copy, after: Copy): News {
  const facts: string[] = []
  if (before.desired && !after.desired) facts.push('Somebody uninstalled this instance.')
  if (!before.desired && after.desired) facts.push('Somebody installed this instance again.')
  if (before.version !== after.version) {
    facts.push(`Version: from ${before.version} to ${after.version}`)
  }
  if (before.namespace !== after.namespace) {
    facts.push(`Namespace: from ${before.namespace} to ${after.namespace}`)
  }
  return { facts, paths: changedPaths(before.values, after.values) }
}

const SHOW_PATHS = 10
const SHOW_CHARS = 200

function NewsList({ news }: { news: News }) {
  const more = news.paths.length - SHOW_PATHS
  return (
    <ul aria-label="Changes on the server" className="list-disc pl-5">
      {news.facts.map((f) => (
        <li key={f}>{f}</li>
      ))}
      {news.paths.slice(0, SHOW_PATHS).map((p) => (
        <li key={JSON.stringify(p)} className="font-mono text-xs break-all">
          {p.join('.')}
        </li>
      ))}
      {more > 0 && <li>and {more} more</li>}
    </ul>
  )
}

function shortValue(v: unknown): string {
  if (v === undefined || v === null) return 'not set'
  const text = JSON.stringify(v)
  return text.length > SHOW_CHARS ? `${text.slice(0, SHOW_CHARS)}…` : text
}

// ConflictList shows both values, but not the ones that the form masks.
function ConflictList({ conflicts, schema }: { conflicts: Conflict[]; schema: unknown }) {
  return (
    <ul aria-label="Conflicts" className="list-disc pl-5 font-mono text-xs break-all">
      {conflicts.map((c) => (
        <li key={JSON.stringify(c.path)}>
          {c.path.join('.')}:{' '}
          {isMasked(schema, c.path)
            ? 'the values are different'
            : `yours is ${shortValue(c.mine)}, the other one is ${shortValue(c.theirs)}`}
        </li>
      ))}
    </ul>
  )
}

function Editor({
  cluster,
  instanceName,
  instance,
  etag,
  live,
  reloaded,
  onReload,
  canWrite,
  isAdmin,
}: {
  cluster: string
  instanceName?: string
  instance?: Instance
  etag?: string
  // live is the instance on the server now. onReload gives the editor that
  // instance: instance and etag change together.
  live?: { instance: Instance; etag?: string }
  // reloaded is the ETag that the last reload gave.
  reloaded?: string
  onReload?: () => void
  canWrite: boolean
  isAdmin: boolean
}) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const { pathname } = useLocation()
  const existing = instance !== undefined
  const existingValues = instance?.values ?? EMPTY
  const here: Pin = { etag, copy: copyOf(instance) }
  const valuesTitle = useId()
  const notes = useId()
  const heading = useRef<HTMLHeadingElement>(null)
  const note = useRef<HTMLDivElement>(null)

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
  // seen is the instance that the user knows. A restored draft brings its own;
  // an old draft has no copy of it. When its rv differs from the instance's rv
  // now, the user must look at the notice before we send the new rv.
  const [seen, setSeen] = useState<{ etag?: string; copy?: Copy }>(() =>
    draft?.etag ? { etag: draft.etag, copy: draft.seen } : here,
  )
  // pin is the instance that the form was filled with.
  const [pin, setPin] = useState<Pin>(() => (draft?.seen && draft.pin ? draft.pin : here))
  // merged is what the last reload changed under the edits, with no conflict.
  const [merged, setMerged] = useState<News | null>(null)
  // keepText is true when a reload came while the YAML box had text. From then
  // on, nothing but the user changes that text.
  const [keepText, setKeepText] = useState(false)
  // valid is the last request that a normal preview accepted.
  const [valid, setValid] = useState<{ name: string; body: InstancePut } | null>(null)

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
  // current is the version the instance runs now.
  const current = versions.find((v) => v.version === instance?.version)
  const stuck = current !== undefined && !installable(current)
  const chosen = canWrite
    ? (choices.find((v) => v.version === version) ??
      startVersion(choices, existing ? (instance.version ?? '') : undefined))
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

  // The base is what the catalog gives this cluster: a preview with no values
  // (D10). When the schema wants a value that only the user can give, the base
  // comes with the reason (invalid), and the form opens on it.
  const baseQ = useQuery({
    queryKey: ['instance-base', cluster, baseName, addonName, chosenVersion, namespace],
    enabled: canWrite && addon !== undefined && chosenVersion !== '',
    staleTime: Infinity,
    queryFn: async () => {
      const { data } = await api.POST('/v1/clusters/{c}/instances/{n}:preview', {
        params: { path: { c: cluster, n: baseName }, query: { allow_invalid: true } },
        body: { addon: addonName, version: chosenVersion, namespace, values: {} },
      })
      return { values: (data?.values ?? {}) as Values, invalid: data?.values_error ?? '' }
    },
  })

  // withFree lays the free-form values on top, as a write does.
  const showFreeform = canWrite && (addon?.allow_freeform_values === true || isAdmin)
  const free = useMemo(() => parseYamlMap(freeform), [freeform])
  const withFree = (v: Values) => (showFreeform && free.value ? mergeValues(v, free.value) : v)
  const pickedVersion = (from: string, to: string) =>
    from !== to && version !== '' && version !== from && version !== to

  // A reload gave another copy of the instance (so does a draft that was made on
  // an older one). Lay what the user changed on top of it. The text in the YAML
  // box stays as it is. When the edits would overwrite a change of somebody else,
  // seen stays old, and the user must choose first.
  const base = baseQ.data?.values
  if (etag !== pin.etag) {
    const { values } = here.copy
    const typed = fallbackText !== null
    const sent = formData && formBase ? diffValues(formBase, formData, pin.copy.values) : pending
    const next = typed ? sent : rebase(pin.copy.values, values, sent)
    setPin(here)
    const moved = version === pin.copy.version && version !== here.copy.version
    if (moved) setVersion(here.copy.version)
    if (typed) setKeepText(true)
    else if (formData && formBase && !moved) {
      setFormData(applyValues(formBase, next))
      setFormGen((g) => g + 1)
    } else {
      // The edits wait for the base of the version. On the old base, a typed value
      // that is the old default would look like no edit and get lost.
      setPending(next)
      setFormData(null)
      setFormBase(null)
    }

    const news = seen.copy && newsOf(seen.copy, here.copy)
    const changes = news ? news.facts.length + news.paths.length : 1
    // The defaults of another version are not known yet, so then every value
    // that both changed counts.
    const defaults = seen.copy?.version === here.copy.version ? (formBase ?? EMPTY) : EMPTY
    const ask =
      !seen.copy ||
      (seen.copy.desired && !here.copy.desired) ||
      (changes > 0 && (typed || free.error !== '')) ||
      pickedVersion(seen.copy.version, here.copy.version) ||
      // The box has text only when the user may use it. The addon of a restored
      // draft is not read yet, so showFreeform does not count here.
      conflictsOf(defaults, values, mergeValues(next, free.value ?? EMPTY), news?.paths ?? [])
        .length > 0
    setMerged(canWrite && ask ? null : (news ?? null))
    if (!canWrite || !ask) setSeen(here)
    // A new base (the first one, or another version's) rebuilds the form and
    // keeps the user's edits and the pinned instance values on top of it.
  } else if (base && base !== formBase && keepText && fallbackText !== null) {
    setFormBase(base)
  } else if (base && base !== formBase) {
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
  const noForm = !usable || problem !== '' || broken === formGen
  const textKept = keepText && fallbackText !== null
  const fallback = noForm || textKept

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
  const final = useMemo(
    () => (shown && showFreeform && free.value ? applyValues(shown, free.value) : shown),
    [shown, showFreeform, free.value],
  )
  const hints = useMemo(
    () => (usable && final ? schemaHints(schema as object, final) : []),
    [usable, schema, final],
  )
  const missing = useMemo(
    () => usable && final !== null && hasMissing(schema as object, final),
    [usable, schema, final],
  )
  // The base does not match the schema: mark the fields that need a value.
  const invalid = baseQ.data?.invalid ?? ''
  const fieldErrors = useMemo(
    () => (invalid && usable && final ? schemaErrors(schema as object, final) : undefined),
    [invalid, usable, schema, final],
  )

  // Save the draft after each change, but not before the user changed something.
  useEffect(() => {
    if (!dirty) return
    const d: Draft = {
      addon: addonName,
      version: chosenVersion,
      name,
      diff: diff ?? pending,
      freeform,
      ...(existing && { etag: seen.etag, seen: seen.copy, pin }),
    }
    saveDraft(pathname, d)
  }, [
    dirty,
    pathname,
    addonName,
    chosenVersion,
    name,
    diff,
    pending,
    freeform,
    existing,
    seen,
    pin,
  ])

  // The Reload button goes away with its note, so move the focus to what the
  // reload did.
  useEffect(() => {
    if (reloaded !== undefined && reloaded === pin.etag) (note.current ?? heading.current)?.focus()
  }, [pin, reloaded])

  const preview = useMutation({
    mutationFn: async (b: InstancePut) => {
      const { data } = await api.POST('/v1/clusters/{c}/instances/{n}:preview', {
        params: { path: { c: cluster, n: target } },
        body: b,
      })
      return { preview: (data ?? {}) as Preview, sent: b, name: target }
    },
    onSuccess: ({ sent, name }) => setValid({ name, body: sent }),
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
    onError: (err) => {
      // The instance changed. Read it now, so the note with Reload shows at once.
      if (existing && err instanceof ApiError && err.status === 412) {
        void qc.invalidateQueries({ queryKey: ['instance', cluster, target, 'live'] })
      }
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
    setKeepText(false)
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
    setKeepText(false)
    setMerged(null)
    setSeen(here)
    preview.reset()
    put.reset()
    heading.current?.focus()
  }

  // keepChanges is the user's yes to what the notice says.
  function keepChanges() {
    setSeen(here)
    heading.current?.focus()
  }

  if (!existing && addons.error) {
    return <Problem error={addons.error} onRetry={() => void addons.refetch()} />
  }
  if (!existing && addons.isPending) return <Skeleton aria-busy="true" className="h-40" />

  const nameShown = name ?? addonName
  const nameBad = nameShown !== '' && !validName(nameShown)
  const busy = put.isPending || preview.isPending
  // The instance changed after the edits began (a draft made on an older rv).
  const changed = existing && canWrite && etag !== undefined && seen.etag !== etag
  const news = changed && seen.copy ? newsOf(seen.copy, here.copy) : null
  const sends = body?.values ?? withFree(pending)
  const conflicts =
    news && fallbackError === ''
      ? conflictsOf(formBase ?? EMPTY, existingValues, sends, news.paths)
      : []
  const versionConflict =
    changed && seen.copy && pickedVersion(seen.copy.version, here.copy.version)
  // The instance on the server is newer than the copy in the editor. It is no
  // news when the user's own save did it: put.data is the new Operation.
  const outdated = existing && rvOf(live?.etag) > rvOf(etag) && !put.isPending && !put.data
  const otherAddon = outdated && live?.instance.addon !== instance.addon
  const blocked =
    body === null ||
    baseQ.isPending ||
    baseQ.isFetching ||
    baseQ.isError ||
    yamlBad ||
    target === '' ||
    (existing && !etag) ||
    changed ||
    outdated ||
    busy
  const last = preview.data
  const stale = last !== undefined && body !== null && !same(last.sent, body)
  // With a base that the schema refuses, a write waits for a valid preview.
  const needsPreview = invalid !== '' && !(valid && valid.name === target && same(valid.body, body))

  // The button and the note name a move to another version.
  const from = instance?.version ?? ''
  const moves = existing && chosenVersion !== '' && chosenVersion !== from
  const older = moves && isOlder(chosenVersion, from)
  const uninstalled = instance?.desired === false
  const verb = !existing
    ? 'Install'
    : uninstalled
      ? 'Install again'
      : older
        ? 'Downgrade'
        : 'Update'
  const action = !moves
    ? verb
    : uninstalled
      ? `Install ${chosenVersion} again`
      : `${verb} to ${chosenVersion}`
  // Preview is off for these 2 reasons, and the write button for one more.
  const whyPreview = [outdated && `${notes}-outdated`, changed && `${notes}-changed`]
    .filter(Boolean)
    .join(' ')
  const why = [needsPreview && `${notes}-preview`, whyPreview].filter(Boolean).join(' ')
  // With no version to change, the form shows the instance, and the edits wait.
  const waiting = canWrite && readOnly && !chosen && !same(pending, existingValues)
  const versionNote = [
    stuck && `Version ${from} takes no changes.`,
    choices.length === 0
      ? 'No version of this addon takes changes now.'
      : moves
        ? uninstalled
          ? `The instance had ${from}. This installs ${chosenVersion}${older ? ', an older version' : ''}.`
          : `${verb} moves the instance from ${from} to ${chosenVersion}${older ? ', an older version' : ''}.`
        : stuck && 'Pick a version to change values.',
  ]
    .filter(Boolean)
    .join(' ')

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
          {canWrite && versionsQ.data && versionNote && (
            <p role="status" className={cn(AMBER, 'self-start px-3 py-2')}>
              {versionNote}
            </p>
          )}
        </div>
      )}

      {shownVersion && (
        <section aria-labelledby={valuesTitle} className="flex flex-col gap-4">
          <h2
            id={valuesTitle}
            ref={heading}
            tabIndex={-1}
            className="text-lg font-semibold outline-none"
          >
            Values
          </h2>
          {canWrite && baseQ.error && (
            <Problem error={baseQ.error} onRetry={() => void baseQ.refetch()} />
          )}
          {waiting && (
            <p role="status" className={cn(AMBER, 'self-start px-3 py-2')}>
              These are the values of the instance. What you typed is kept, and it comes back when{' '}
              {choices.length > 0 ? 'you pick a version' : 'a version takes changes'}.
            </p>
          )}
          {shown === null && !baseQ.error && <Skeleton aria-busy="true" className="h-32" />}
          {shown !== null &&
            (fallback ? (
              <>
                <p className="text-muted-foreground text-sm">
                  {!noForm
                    ? 'This version has a form. Discard the draft to use it.'
                    : usable
                      ? 'This schema cannot be shown as a form.'
                      : 'This version has no values schema.'}
                </p>
                {textKept && !changed && (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className="self-start"
                    onClick={discardDraft}
                  >
                    Discard draft
                  </Button>
                )}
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
                errors={fieldErrors}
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

          {canWrite && needsPreview && (
            <div
              id={`${notes}-preview`}
              role="status"
              className={cn(AMBER, 'flex flex-col gap-1 p-3')}
            >
              <p>
                {missing
                  ? 'Some values are missing. Fill them in, then press Preview.'
                  : hints.length > 0
                    ? 'Some values do not match the schema. Correct them, then press Preview.'
                    : 'This version needs values from you, so press Preview first.'}{' '}
                {verb} works after a valid preview.
              </p>
              {hints.length > 0 && (
                <p>The server checked the values of the catalog, before yours: {invalid}</p>
              )}
            </div>
          )}
          {preview.error && <MutationError error={preview.error} />}
          {put.error && <MutationError error={put.error} />}
          {nothing && <p role="status">Nothing changed.</p>}
          {outdated && (
            <div
              id={`${notes}-outdated`}
              role="status"
              className={cn(AMBER, 'flex flex-col items-start gap-2 p-3')}
            >
              <p>
                The instance changed after you opened this page. Reload it to get its values and
                version.
                {canWrite &&
                  (otherAddon
                    ? ` It has the addon ${live?.instance.addon} now, so Reload throws away what you typed.`
                    : ' What you typed stays.')}
              </p>
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={() => {
                  setNothing(false)
                  preview.reset()
                  put.reset()
                  void versionsQ.refetch()
                  onReload?.()
                }}
              >
                Reload
              </Button>
            </div>
          )}
          {merged && !changed && (
            <div
              ref={note}
              role="status"
              tabIndex={-1}
              className={cn(AMBER, 'flex flex-col gap-1 p-3 outline-none')}
            >
              <p>
                The page shows the instance as it is now.
                {merged.facts.length + merged.paths.length > 0 && ' This changed on the server:'}
              </p>
              <NewsList news={merged} />
            </div>
          )}
          {changed && (
            <div
              id={`${notes}-changed`}
              ref={note}
              role="alert"
              tabIndex={-1}
              className={cn(AMBER, 'flex flex-col gap-2 p-3 outline-none')}
            >
              <p>
                This instance changed since you started editing. Check your changes, or discard the
                draft.
              </p>
              {news && news.facts.length + news.paths.length > 0 && (
                <>
                  <p>This changed on the server:</p>
                  <NewsList news={news} />
                </>
              )}
              {versionConflict && (
                <p>
                  You picked version {version}, and the instance has {here.copy.version} now.
                </p>
              )}
              {fallbackError !== '' && <p>The page compares your text when its YAML is correct.</p>}
              {conflicts.length > 0 && (
                <>
                  <p>Your values are different. Keep my changes overwrites the other ones:</p>
                  <ConflictList conflicts={conflicts} schema={schema} />
                </>
              )}
              {textKept && (
                <p>
                  The text in the box did not change. {verb} sends the values in it
                  {chosenVersion && ` for version ${chosenVersion}`}.
                </p>
              )}
              <div className="flex gap-2">
                <Button type="button" size="sm" variant="outline" onClick={keepChanges}>
                  Keep my changes
                </Button>
                <Button type="button" size="sm" variant="outline" onClick={discardDraft}>
                  Discard draft
                </Button>
              </div>
            </div>
          )}
          {canWrite && removed.length > 0 && (
            <p role="status" className={cn(AMBER, 'self-start px-3 py-2')}>
              {removalText(removed)}
            </p>
          )}

          {canWrite && (
            <div className="flex gap-2">
              <Button
                type="button"
                variant="outline"
                disabled={blocked}
                aria-describedby={whyPreview || undefined}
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
                disabled={blocked || needsPreview}
                aria-describedby={why || undefined}
                onClick={() => {
                  if (!body) return
                  preview.reset()
                  put.mutate(body)
                }}
              >
                {action}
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
