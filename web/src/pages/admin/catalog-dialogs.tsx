import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useId, useState, type ReactNode } from 'react'
import { api } from '@/api/client'
import type { components } from '@/api/schema'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { NativeSelect } from '@/components/native-select'
import { Problem } from '@/components/problem'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { toYaml } from '@/components/values-form'
import { checkYaml, YamlField } from '@/components/yaml-field'
import { AMBER, cn } from '@/lib/utils'
import { same, type Values } from '@/lib/values-diff'
import { MutationError, RELOAD } from '../cluster-actions'

type Addon = components['schemas']['Addon']
type AddonVersion = components['schemas']['AddonVersion']
type Overlay = components['schemas']['Overlay']

export const NAME_PATTERN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
const NAME_HINT = 'Use lower-case letters, digits and -. At most 63 characters.'

type Body = Record<string, unknown>

// useDone refreshes what the admin pages show after a write.
function useDone() {
  const client = useQueryClient()
  return async () => {
    await Promise.all([
      client.invalidateQueries({ queryKey: ['list'] }),
      client.invalidateQueries({ queryKey: ['admin-addon'] }),
    ])
  }
}

function TextField({
  label,
  value,
  onChange,
  error,
  hint,
  disabled,
  type,
  placeholder,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  error?: string
  hint?: ReactNode
  disabled?: boolean
  type?: string
  placeholder?: string
}) {
  const id = useId()
  return (
    <div className="flex flex-col gap-1.5">
      <label htmlFor={id} className="text-sm font-medium">
        {label}
      </label>
      <Input
        id={id}
        type={type}
        value={value}
        placeholder={placeholder}
        disabled={disabled}
        autoComplete="off"
        aria-invalid={error ? true : undefined}
        onChange={(e) => onChange(e.target.value)}
      />
      {hint && !error && <p className="text-muted-foreground text-xs">{hint}</p>}
      {error && <p className="text-destructive text-sm">{error}</p>}
    </div>
  )
}

// useRow reads one row and its ETag when its dialog opens. A refetch never
// replaces it, so the ETag is the one the user saw.
function useRow<T>(key: string[], get: () => Promise<{ data?: T; response: Response }>) {
  return useQuery({
    queryKey: ['admin-addon', 'row', ...key],
    gcTime: 0,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
    queryFn: async () => {
      const { data, response } = await get()
      return { row: data as T, etag: response.headers.get('ETag') ?? undefined }
    },
  })
}

// RowDialog shows a loading dialog until the row is read, then the form.
function RowDialog<T>({
  title,
  query,
  onClose,
  children,
}: {
  title: string
  query: ReturnType<typeof useRow<T>>
  onClose: () => void
  children: (row: T, etag: string | undefined) => ReactNode
}) {
  if (query.data) return <>{children(query.data.row, query.data.etag)}</>
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={title}
      description="Reading the current values."
      confirmLabel="Save"
      pending
      onConfirm={() => {}}
    >
      {query.error ? (
        <Problem error={query.error} />
      ) : (
        <Skeleton aria-busy="true" className="h-24" />
      )}
    </ConfirmDialog>
  )
}

function NoRv({ etag }: { etag: string | undefined }) {
  return etag ? null : <p role="alert">{RELOAD}</p>
}

// ---- addon ----

const POLICIES = ['cascade', 'orphan'] as const
const list = (text: string) =>
  text
    .split(',')
    .map((s) => s.trim())
    .filter((s) => s !== '')

export function AddonDialog({
  addon,
  etag,
  onClose,
  onDone,
}: {
  addon?: Addon
  etag?: string
  onClose: () => void
  onDone?: (name: string) => void
}) {
  const edit = addon !== undefined
  const done = useDone()
  const [name, setName] = useState(addon?.name ?? '')
  const [category, setCategory] = useState(addon?.category ?? '')
  const [ns, setNs] = useState(addon?.target_namespace ?? '')
  const [deps, setDeps] = useState((addon?.depends_on ?? []).join(', '))
  const [freeform, setFreeform] = useState(addon?.allow_freeform_values ?? false)
  const [selector, setSelector] = useState(addon?.install_selector ?? '')
  const [policy, setPolicy] = useState<string>(addon?.uninstall_policy || 'cascade')
  const freeId = useId()

  const nameBad = !edit && name !== '' && !NAME_PATTERN.test(name)
  const body: Body = edit
    ? {
        ...(category !== (addon.category ?? '') ? { category } : {}),
        ...(ns !== (addon.target_namespace ?? '') ? { target_namespace: ns } : {}),
        ...(!same(list(deps), addon.depends_on ?? []) ? { depends_on: list(deps) } : {}),
        ...(freeform !== (addon.allow_freeform_values ?? false)
          ? { allow_freeform_values: freeform }
          : {}),
        ...(selector !== (addon.install_selector ?? '') ? { install_selector: selector } : {}),
        ...(policy !== (addon.uninstall_policy || 'cascade') ? { uninstall_policy: policy } : {}),
      }
    : {
        name,
        category,
        target_namespace: ns,
        depends_on: list(deps),
        allow_freeform_values: freeform,
        install_selector: selector,
        uninstall_policy: policy,
      }
  const invalid = edit
    ? Object.keys(body).length === 0 || ns === ''
    : name === '' || nameBad || ns === ''

  const mutation = useMutation({
    mutationFn: async () => {
      if (edit) {
        if (!etag) throw new Error(RELOAD)
        await api.PATCH('/v1/addons/{a}', {
          params: { path: { a: addon.name ?? '' }, header: { 'If-Match': etag } },
          body: body as never,
        })
        return addon.name ?? ''
      }
      await api.POST('/v1/addons', { body: body as unknown as Addon })
      return name
    },
    onSuccess: async (n) => {
      await done()
      onClose()
      onDone?.(n)
    },
  })

  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={edit ? `Edit ${addon.name}` : 'Create addon'}
      description="An addon you write here belongs to the API, not to a catalog source."
      confirmLabel={edit ? 'Save' : 'Create'}
      pending={invalid || (edit && !etag) || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      <div className="flex flex-col gap-3">
        <TextField
          label="Name"
          value={name}
          onChange={setName}
          disabled={edit}
          error={nameBad ? NAME_HINT : undefined}
        />
        <TextField label="Category" value={category} onChange={setCategory} />
        <TextField label="Target namespace" value={ns} onChange={setNs} />
        <TextField
          label="Depends on"
          value={deps}
          onChange={setDeps}
          hint="Addon names, separated by commas."
        />
        <TextField label="Install selector" value={selector} onChange={setSelector} />
        <div className="flex flex-col gap-1.5">
          <label htmlFor={`${freeId}-p`} className="text-sm font-medium">
            Uninstall policy
          </label>
          <NativeSelect
            id={`${freeId}-p`}
            value={policy}
            onChange={(e) => setPolicy(e.target.value)}
          >
            {POLICIES.map((p) => (
              <option key={p} value={p}>
                {p}
              </option>
            ))}
          </NativeSelect>
        </div>
        <label htmlFor={freeId} className="flex items-center gap-2 text-sm">
          <input
            id={freeId}
            type="checkbox"
            checked={freeform}
            onChange={(e) => setFreeform(e.target.checked)}
          />
          Allow free-form values
        </label>
      </div>
      {edit && <NoRv etag={etag} />}
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

export function DeleteAddonDialog({
  name,
  etag,
  onClose,
  onDone,
}: {
  name: string
  etag: string | undefined
  onClose: () => void
  onDone: () => void
}) {
  const done = useDone()
  const mutation = useMutation({
    mutationFn: async () => {
      if (!etag) throw new Error(RELOAD)
      await api.DELETE('/v1/addons/{a}', {
        params: { path: { a: name }, header: { 'If-Match': etag } },
      })
    },
    onSuccess: async () => {
      await done()
      onClose()
      onDone()
    },
  })
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title="Delete addon"
      description={
        <>
          This deletes <span className="font-mono">{name}</span> with its versions and overlays. The
          server refuses it while an instance uses the addon.
        </>
      }
      confirmLabel="Delete addon"
      typeToConfirm={name}
      destructive
      pending={!etag || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      <NoRv etag={etag} />
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

// ---- version ----

const STATUSES = ['available', 'default', 'deprecated', 'blocked'] as const

function VersionForm({
  addon,
  version,
  etag,
  onClose,
}: {
  addon: string
  version?: AddonVersion
  etag?: string
  onClose: () => void
}) {
  const edit = version !== undefined
  const done = useDone()
  const [ver, setVer] = useState(version?.version ?? '')
  const [repo, setRepo] = useState(version?.artifact?.repo_url ?? '')
  const [chart, setChart] = useState(version?.artifact?.chart ?? '')
  const [rev, setRev] = useState(version?.artifact?.target_revision ?? '')
  const [min, setMin] = useState(version?.k8s_min ?? '')
  const [max, setMax] = useState(version?.k8s_max ?? '')
  const [status, setStatus] = useState(version?.status ?? 'available')
  const [defaults, setDefaults] = useState(toYaml(version?.default_values ?? {}))
  const [schema, setSchema] = useState(version?.values_schema ? toYaml(version.values_schema) : '')
  const statusId = useId()

  const d = checkYaml(defaults)
  const s = checkYaml(schema, { schema: true })
  const yamlBad = d.value === null || s.value === null

  let body: Body = {}
  if (edit) {
    if (status !== version.status) body.status = status
    if (min !== (version.k8s_min ?? '')) body.k8s_min = min
    if (max !== (version.k8s_max ?? '')) body.k8s_max = max
    if (d.value && !same(d.value, version.default_values ?? {})) body.default_values = d.value
    if (s.value && !same(s.value, version.values_schema ?? {})) body.values_schema = s.value
  } else {
    body = {
      version: ver,
      artifact: { repo_url: repo, chart, target_revision: rev },
      ...(min !== '' ? { k8s_min: min } : {}),
      ...(max !== '' ? { k8s_max: max } : {}),
      ...(defaults.trim() !== '' && d.value ? { default_values: d.value } : {}),
      ...(schema.trim() !== '' && s.value ? { values_schema: s.value } : {}),
    }
  }
  const missingText = !edit && (ver === '' || repo === '' || chart === '' || rev === '')
  const invalid = yamlBad || missingText || (edit && Object.keys(body).length === 0)

  const mutation = useMutation({
    mutationFn: async () => {
      if (edit) {
        if (!etag) throw new Error(RELOAD)
        await api.PATCH('/v1/addons/{a}/versions/{v}', {
          params: { path: { a: addon, v: version.version ?? '' }, header: { 'If-Match': etag } },
          body: body as never,
        })
        return
      }
      await api.POST('/v1/addons/{a}/versions', {
        params: { path: { a: addon } },
        body: body as unknown as AddonVersion,
      })
    },
    onSuccess: async () => {
      await done()
      onClose()
    },
  })

  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={edit ? `Edit version ${version.version}` : 'Add version'}
      description={
        edit
          ? 'The server refuses a change of the chart or the values while an instance uses this version.'
          : `A new version of ${addon}.`
      }
      confirmLabel={edit ? 'Save' : 'Create'}
      pending={invalid || (edit && !etag) || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      <div className="flex max-h-[60vh] flex-col gap-3 overflow-y-auto px-0.5">
        {!edit && (
          <>
            <TextField label="Version" value={ver} onChange={setVer} />
            <TextField label="Repository URL" value={repo} onChange={setRepo} />
            <TextField label="Chart" value={chart} onChange={setChart} />
            <TextField label="Target revision" value={rev} onChange={setRev} />
          </>
        )}
        {edit && (
          <div className="flex flex-col gap-1.5">
            <label htmlFor={statusId} className="text-sm font-medium">
              Status
            </label>
            <NativeSelect
              id={statusId}
              value={status}
              onChange={(e) => setStatus(e.target.value as typeof status)}
            >
              {[...new Set<string>([...STATUSES, version.status ?? ''])]
                .filter((x) => x !== '')
                .map((x) => (
                  <option key={x} value={x}>
                    {x}
                  </option>
                ))}
            </NativeSelect>
          </div>
        )}
        <TextField label="K8s min" value={min} onChange={setMin} placeholder="1.30" />
        <TextField label="K8s max" value={max} onChange={setMax} placeholder="1.34" />
        <YamlField label="Default values (YAML)" value={defaults} onChange={setDefaults} />
        <YamlField label="Values schema (YAML)" value={schema} onChange={setSchema} schema />
      </div>
      {edit && <NoRv etag={etag} />}
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

export function AddVersionDialog({ addon, onClose }: { addon: string; onClose: () => void }) {
  return <VersionForm addon={addon} onClose={onClose} />
}

export function EditVersionDialog({
  addon,
  version,
  onClose,
}: {
  addon: string
  version: string
  onClose: () => void
}) {
  const q = useRow<AddonVersion>(['version', addon, version], () =>
    api.GET('/v1/addons/{a}/versions/{v}', { params: { path: { a: addon, v: version } } }),
  )
  return (
    <RowDialog title={`Edit version ${version}`} query={q} onClose={onClose}>
      {(row, etag) => <VersionForm addon={addon} version={row} etag={etag} onClose={onClose} />}
    </RowDialog>
  )
}

export function DeleteVersionDialog({
  addon,
  version,
  onClose,
}: {
  addon: string
  version: string
  onClose: () => void
}) {
  const q = useRow<AddonVersion>(['version', addon, version], () =>
    api.GET('/v1/addons/{a}/versions/{v}', { params: { path: { a: addon, v: version } } }),
  )
  return (
    <DeleteRow
      title={`Delete version ${version}`}
      description={`This deletes version ${version} of ${addon}. The server refuses it while an instance uses it.`}
      confirmLabel="Delete version"
      query={q}
      onClose={onClose}
      remove={(etag) =>
        api.DELETE('/v1/addons/{a}/versions/{v}', {
          params: { path: { a: addon, v: version }, header: { 'If-Match': etag } },
        })
      }
    />
  )
}

function DeleteRow<T>({
  title,
  description,
  confirmLabel,
  typeToConfirm,
  query,
  onClose,
  remove,
}: {
  title: string
  description: string
  confirmLabel: string
  typeToConfirm?: string
  query: ReturnType<typeof useRow<T>>
  onClose: () => void
  remove: (etag: string) => Promise<unknown>
}) {
  const done = useDone()
  const etag = query.data?.etag
  const mutation = useMutation({
    mutationFn: async () => {
      if (!etag) throw new Error(RELOAD)
      await remove(etag)
    },
    onSuccess: async () => {
      await done()
      onClose()
    },
  })
  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={title}
      description={description}
      confirmLabel={confirmLabel}
      typeToConfirm={typeToConfirm}
      destructive
      pending={!etag || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      {query.error && <Problem error={query.error} />}
      {query.data && <NoRv etag={etag} />}
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

// ---- overlay ----

// SOON is when a new or changed overlay reaches running addons: the reconciler
// builds their values again in its next pass, and ArgoCD prunes what they do not
// turn on any more.
const SOON = 'within about a minute, with no approval and no preview'

function OverlayForm({
  addon,
  overlay,
  etag,
  onClose,
}: {
  addon: string
  overlay?: Overlay
  etag?: string
  onClose: () => void
}) {
  const edit = overlay !== undefined
  const done = useDone()
  const [name, setName] = useState(overlay?.name ?? '')
  const [selector, setSelector] = useState(overlay?.selector ?? '')
  const [priority, setPriority] = useState(String(overlay?.priority ?? 0))
  const [values, setValues] = useState(toYaml(overlay?.values ?? {}))

  const v = checkYaml(values)
  const prio = Number(priority)
  const prioBad = priority.trim() === '' || !Number.isInteger(prio)
  const nameBad = !edit && name !== '' && !NAME_PATTERN.test(name)

  const body: Body = {}
  if (edit) {
    if (selector !== (overlay.selector ?? '')) body.selector = selector
    if (!prioBad && prio !== (overlay.priority ?? 0)) body.priority = prio
    if (v.value && !same(v.value, (overlay.values ?? {}) as Values)) body.values = v.value
  } else {
    Object.assign(body, { name, selector, priority: prio, values: v.value ?? {} })
  }
  const invalid =
    v.value === null || prioBad || nameBad || (edit ? Object.keys(body).length === 0 : name === '')

  const mutation = useMutation({
    mutationFn: async () => {
      if (edit) {
        if (!etag) throw new Error(RELOAD)
        await api.PATCH('/v1/addons/{a}/overlays/{o}', {
          params: { path: { a: addon, o: overlay.name ?? '' }, header: { 'If-Match': etag } },
          body: body as never,
        })
        return
      }
      await api.POST('/v1/addons/{a}/overlays', {
        params: { path: { a: addon } },
        body: body as unknown as Overlay,
      })
    },
    onSuccess: async () => {
      await done()
      onClose()
    },
  })

  return (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && onClose()}
      title={edit ? `Edit overlay ${overlay.name}` : 'Add overlay'}
      description="An overlay changes the values of every instance its selector matches. A higher priority wins."
      confirmLabel={edit ? 'Save' : 'Create'}
      pending={invalid || (edit && !etag) || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      <div className="flex max-h-[60vh] flex-col gap-3 overflow-y-auto px-0.5">
        <p role="note" className={cn(AMBER, 'shrink-0 p-3')}>
          The values of every instance of {addon} on{' '}
          {edit ? 'a cluster that matches the old or the new selector' : 'a matching cluster'}{' '}
          change {SOON}. Objects that the new values turn off are deleted.
        </p>
        <TextField
          label="Name"
          value={name}
          onChange={setName}
          disabled={edit}
          error={nameBad ? NAME_HINT : undefined}
        />
        <TextField
          label="Selector"
          value={selector}
          onChange={setSelector}
          placeholder="env=prod"
          hint="A Kubernetes label selector for the cluster. Empty matches every cluster."
        />
        <TextField
          label="Priority"
          type="number"
          value={priority}
          onChange={setPriority}
          error={prioBad ? 'Priority must be a whole number.' : undefined}
        />
        <YamlField label="Values (YAML)" value={values} onChange={setValues} />
      </div>
      {edit && <NoRv etag={etag} />}
      {mutation.error && <MutationError error={mutation.error} />}
    </ConfirmDialog>
  )
}

export function AddOverlayDialog({ addon, onClose }: { addon: string; onClose: () => void }) {
  return <OverlayForm addon={addon} onClose={onClose} />
}

export function EditOverlayDialog({
  addon,
  overlay,
  onClose,
}: {
  addon: string
  overlay: string
  onClose: () => void
}) {
  const q = useRow<Overlay>(['overlay', addon, overlay], () =>
    api.GET('/v1/addons/{a}/overlays/{o}', { params: { path: { a: addon, o: overlay } } }),
  )
  return (
    <RowDialog title={`Edit overlay ${overlay}`} query={q} onClose={onClose}>
      {(row, etag) => <OverlayForm addon={addon} overlay={row} etag={etag} onClose={onClose} />}
    </RowDialog>
  )
}

export function DeleteOverlayDialog({
  addon,
  overlay,
  onClose,
}: {
  addon: string
  overlay: string
  onClose: () => void
}) {
  const q = useRow<Overlay>(['overlay', addon, overlay], () =>
    api.GET('/v1/addons/{a}/overlays/{o}', { params: { path: { a: addon, o: overlay } } }),
  )
  return (
    <DeleteRow
      title={`Delete overlay ${overlay}`}
      description={`This deletes overlay ${overlay} of ${addon}. The server refuses it while the overlay matches a cluster with an instance of ${addon}. To take it away from running addons, first edit its selector: their values then change ${SOON}, and objects that only this overlay turned on are deleted.`}
      confirmLabel="Delete overlay"
      typeToConfirm={overlay}
      query={q}
      onClose={onClose}
      remove={(etag) =>
        api.DELETE('/v1/addons/{a}/overlays/{o}', {
          params: { path: { a: addon, o: overlay }, header: { 'If-Match': etag } },
        })
      }
    />
  )
}
