import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useId, useState, type FormEvent, type ReactNode } from 'react'
import { useNavigate } from 'react-router'
import { api } from '@/api/client'
import type { components } from '@/api/schema'
import {
  ClusterFields,
  EMPTY_META,
  Field,
  metaRequest,
  text,
  type ClusterMeta,
} from '@/components/cluster-fields'
import { EMPTY_KUBECONFIG, KubeconfigField, pickedContext } from '@/components/kubeconfig-field'
import { NativeSelect } from '@/components/native-select'
import { PemField } from '@/components/pem-field'
import { Problem } from '@/components/problem'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { toBase64 } from '@/lib/kubeconfig'

type OnboardRequest = components['schemas']['OnboardRequest']
type Inventory = components['schemas']['InventoryStatus']

const NAME_PATTERN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
const BUILTIN = 'builtin'
const BOTH = 'Use the pasted text or the ref, not both.'

type Strategy = 'serviceaccount-token' | 'provided-token'

const LOGINS: { value: Strategy; label: string }[] = [
  { value: 'serviceaccount-token', label: 'ServiceAccount (recommended)' },
  { value: 'provided-token', label: 'Token' },
]

// Endpoint is how ArgoCD reaches the cluster. The CA is PEM text here.
type Endpoint = { server: string; ca: string; serverName: string; proxyUrl: string }

type Refs = { kubeconfig: string; ca: string; token: string }

type ServiceAccount = { namespace: string; name: string; clusterRole: string }

type FormState = {
  name: string
  inventory: string
  argocd: string
  meta: ClusterMeta
  strategy: Strategy
  // The payload of the pasted kubeconfig. Empty when there is none.
  kubeconfig: string
  token: string
  endpoint: Endpoint
  refs: Refs
  sa: ServiceAccount
}

// compact leaves out each field that is empty.
function compact<T extends Record<string, string>>(o: T): Partial<T> {
  return Object.fromEntries(
    Object.entries(o)
      .map(([k, v]) => [k, v.trim()])
      .filter(([, v]) => v !== ''),
  ) as Partial<T>
}

function buildAuth(f: FormState): OnboardRequest['auth'] {
  const config =
    f.strategy === 'serviceaccount-token'
      ? compact({
          namespace: f.sa.namespace,
          name: f.sa.name,
          cluster_role: f.sa.clusterRole,
        })
      : compact({ token_ref: f.refs.token })
  return {
    strategy: f.strategy,
    // The generated types for config and material are empty objects. Both take
    // string fields.
    ...(Object.keys(config).length > 0 ? { config: config as Record<string, never> } : {}),
    ...(f.strategy === 'provided-token' && f.token.trim() !== ''
      ? { material: { token: f.token.trim() } as unknown as Record<string, never> }
      : {}),
  }
}

function buildRequest(f: FormState): OnboardRequest {
  const req: OnboardRequest = {
    name: f.name.trim(),
    inventory: f.inventory,
    argocd_instance: f.argocd,
    auth: buildAuth(f),
  }
  if (f.strategy === 'serviceaccount-token') {
    const access = compact({ kubeconfig: f.kubeconfig, kubeconfig_ref: f.refs.kubeconfig })
    // The server defaults access.provider to inline.
    if (Object.keys(access).length > 0) req.access = access as OnboardRequest['access']
  }
  // With an inventory, env, provider, labels and endpoint come from it.
  // Sending them is a 400.
  if (f.inventory === BUILTIN) {
    Object.assign(req, metaRequest(f.meta))
    req.argocd_endpoint = {
      server: f.endpoint.server.trim(),
      ...compact({
        ca_data: f.endpoint.ca.trim() === '' ? '' : toBase64(f.endpoint.ca),
        ca_ref: f.refs.ca,
        server_name: f.endpoint.serverName,
        proxy_url: f.endpoint.proxyUrl,
      }),
    }
  }
  return req
}

function TextField({
  label,
  hint,
  value,
  onChange,
  type,
  mono,
  placeholder,
}: {
  label: string
  hint?: ReactNode
  value: string
  onChange: (v: string) => void
  type?: 'password' | 'url'
  mono?: boolean
  placeholder?: string
}) {
  return (
    <Field label={label} hint={hint}>
      {(id) => (
        <Input
          id={id}
          type={type}
          value={value}
          placeholder={placeholder}
          onChange={(e) => onChange(e.target.value)}
          autoComplete="off"
          className={mono ? 'font-mono' : undefined}
        />
      )}
    </Field>
  )
}

function Form({ instances, onClose }: { instances: string[]; onClose: () => void }) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const inventories = useQuery({
    queryKey: ['inventories'],
    queryFn: async () => {
      const { data } = await api.GET('/v1/inventories')
      return (data?.items ?? []) as Inventory[]
    },
  })
  const [name, setName] = useState('')
  const [inventory, setInventory] = useState<string | null>(null)
  const [argocd, setArgocd] = useState(instances.length === 1 ? (instances[0] ?? '') : '')
  const [meta, setMeta] = useState(EMPTY_META)
  const [advanced, setAdvanced] = useState(false)
  const [strategy, setStrategy] = useState<Strategy>('serviceaccount-token')
  // The kubeconfig and the token hold a login. They stay in this state only.
  const [kubeconfig, setKubeconfig] = useState(EMPTY_KUBECONFIG)
  const [token, setToken] = useState('')
  // Only what the user typed. Every other field comes from the kubeconfig.
  const [edits, setEdits] = useState<Partial<Endpoint>>({})
  const [refs, setRefs] = useState<Refs>({ kubeconfig: '', ca: '', token: '' })
  const [sa, setSa] = useState<ServiceAccount>({ namespace: '', name: '', clusterRole: '' })
  const advancedId = useId()

  const names = (inventories.data ?? []).map((i) => i.name)
  const chosen = inventory ?? names[0] ?? BUILTIN
  const nameBad = name !== '' && (name.length > 63 || !NAME_PATTERN.test(name))

  const found = pickedContext(kubeconfig)
  const endpoint: Endpoint = {
    server: edits.server ?? found?.server ?? '',
    // A CA ref takes the place of the CA of the kubeconfig.
    ca: edits.ca ?? (text(refs.ca) ? '' : (found?.caPem ?? '')),
    serverName: edits.serverName ?? found?.serverName ?? '',
    proxyUrl: edits.proxyUrl ?? found?.proxyUrl ?? '',
  }
  const usesSa = strategy === 'serviceaccount-token'
  const pasted = kubeconfig.text.trim() !== ''
  const bothKubeconfig = usesSa && pasted && !!text(refs.kubeconfig)
  const bothCa = chosen === BUILTIN && !!text(endpoint.ca) && !!text(refs.ca)
  const bothToken = !usesSa && !!text(token) && !!text(refs.token)
  const blocked = (pasted && !found) || bothKubeconfig || bothCa || bothToken

  const edit = (patch: Partial<Endpoint>) => setEdits((e) => ({ ...e, ...patch }))
  const setRef = (patch: Partial<Refs>) => setRefs((r) => ({ ...r, ...patch }))

  // The mutation takes no variables: TanStack Query keeps them in its cache,
  // and this request can hold a login.
  const mutation = useMutation({
    gcTime: 0,
    mutationFn: async () => {
      const body = buildRequest({
        name,
        inventory: chosen,
        argocd,
        meta,
        strategy,
        kubeconfig: found?.payload ?? '',
        token,
        endpoint,
        refs,
        sa,
      })
      await api.POST('/v1/clusters', { body })
      return body.name
    },
    onSuccess: (cluster) => {
      void qc.invalidateQueries({ queryKey: ['list', '/v1/clusters'] })
      void qc.invalidateQueries({ queryKey: ['summary'] })
      onClose()
      void navigate(`/clusters/${encodeURIComponent(cluster)}`)
    },
  })

  function submit(e: FormEvent) {
    e.preventDefault()
    if (!blocked && !mutation.isPending) mutation.mutate()
  }

  return (
    <form onSubmit={submit} className="flex flex-col gap-4" noValidate>
      <KubeconfigField
        value={kubeconfig}
        onChange={setKubeconfig}
        hint={
          usesSa
            ? 'runtime-manager uses it for this request only and never stores it. The server and the CA come from it.'
            : 'Only the server and the CA are read from it. It is not sent.'
        }
      />
      <Field
        label="Name"
        hint={
          nameBad
            ? 'Use lowercase letters, digits and dashes. Start and end with a letter or digit. Max 63 characters.'
            : undefined
        }
      >
        {(id) => (
          <Input
            id={id}
            value={name}
            onChange={(e) => setName(e.target.value)}
            autoComplete="off"
            aria-invalid={nameBad}
            className="font-mono"
          />
        )}
      </Field>
      {names.length > 0 && (
        <Field
          label="Inventory"
          hint="An inventory gives the environment, provider, labels and endpoint."
        >
          {(id) => (
            <NativeSelect id={id} value={chosen} onChange={(e) => setInventory(e.target.value)}>
              {names.map((n) => (
                <option key={n} value={n}>
                  {n}
                </option>
              ))}
              <option value={BUILTIN}>builtin (enter the details here)</option>
            </NativeSelect>
          )}
        </Field>
      )}
      <Field label="ArgoCD instance">
        {(id) => (
          <NativeSelect id={id} value={argocd} onChange={(e) => setArgocd(e.target.value)}>
            <option value="">Choose an instance</option>
            {instances.map((n) => (
              <option key={n} value={n}>
                {n}
              </option>
            ))}
          </NativeSelect>
        )}
      </Field>
      {chosen === BUILTIN && <ClusterFields value={meta} onChange={setMeta} />}

      <Button
        type="button"
        variant="outline"
        size="sm"
        className="self-start"
        aria-expanded={advanced}
        aria-controls={advancedId}
        onClick={() => setAdvanced((o) => !o)}
      >
        Advanced
      </Button>
      <div id={advancedId} hidden={!advanced} className={advanced ? 'flex flex-col gap-4' : ''}>
        {advanced && (
          <>
            <Field
              label="Login"
              hint={
                usesSa
                  ? 'How ArgoCD logs in. runtime-manager makes the ServiceAccount kube-system/argocd-manager with the ClusterRole cluster-admin, unless you give other values below.'
                  : 'How ArgoCD logs in. It uses the token that you give, and runtime-manager makes nothing on the cluster.'
              }
            >
              {(id) => (
                <NativeSelect
                  id={id}
                  value={strategy}
                  onChange={(e) => setStrategy(e.target.value as Strategy)}
                >
                  {LOGINS.map((l) => (
                    <option key={l.value} value={l.value}>
                      {l.label}
                    </option>
                  ))}
                </NativeSelect>
              )}
            </Field>
            {usesSa ? (
              <>
                <TextField
                  label="Kubeconfig ref"
                  hint={
                    bothKubeconfig
                      ? BOTH
                      : 'In place of a pasted kubeconfig, for example k8s-secret://ns/name/key. runtime-manager can then log in again later.'
                  }
                  value={refs.kubeconfig}
                  onChange={(kubeconfig) => setRef({ kubeconfig })}
                  mono
                />
                <div className="grid gap-4 sm:grid-cols-3">
                  <TextField
                    label="ServiceAccount namespace"
                    value={sa.namespace}
                    onChange={(namespace) => setSa({ ...sa, namespace })}
                    placeholder="kube-system"
                  />
                  <TextField
                    label="ServiceAccount name"
                    value={sa.name}
                    onChange={(n) => setSa({ ...sa, name: n })}
                    placeholder="argocd-manager"
                  />
                  <TextField
                    label="Cluster role"
                    value={sa.clusterRole}
                    onChange={(clusterRole) => setSa({ ...sa, clusterRole })}
                    placeholder="cluster-admin"
                  />
                </div>
              </>
            ) : (
              <>
                <TextField
                  label="Token"
                  type="password"
                  hint="runtime-manager gives it to ArgoCD and never stores it."
                  value={token}
                  onChange={setToken}
                />
                <TextField
                  label="Token ref"
                  hint={
                    bothToken
                      ? BOTH
                      : 'In place of a pasted token, for example k8s-secret://ns/name/token.'
                  }
                  value={refs.token}
                  onChange={(t) => setRef({ token: t })}
                  mono
                />
              </>
            )}
            {chosen === BUILTIN && (
              <>
                <TextField
                  label="Server for ArgoCD"
                  type="url"
                  hint="Change it when ArgoCD reaches the cluster at another address."
                  placeholder="https://k8s.example.com:6443"
                  value={endpoint.server}
                  onChange={(server) => edit({ server })}
                />
                <PemField
                  label="CA certificate (PEM)"
                  value={endpoint.ca}
                  onChange={(ca) => edit({ ca })}
                />
                <TextField
                  label="CA ref"
                  hint={bothCa ? BOTH : 'In place of a CA certificate.'}
                  value={refs.ca}
                  onChange={(ca) => setRef({ ca })}
                  mono
                />
                <div className="grid gap-4 sm:grid-cols-2">
                  <TextField
                    label="Server name (optional)"
                    value={endpoint.serverName}
                    onChange={(serverName) => edit({ serverName })}
                  />
                  <TextField
                    label="Proxy URL (optional)"
                    value={endpoint.proxyUrl}
                    onChange={(proxyUrl) => edit({ proxyUrl })}
                  />
                </div>
              </>
            )}
          </>
        )}
      </div>
      {/* A conflict in a closed Advanced would block with no reason. */}
      {!advanced && (bothKubeconfig || bothCa || bothToken) && (
        <p role="alert" className="text-destructive text-sm">
          {BOTH} See Advanced.
        </p>
      )}

      {inventories.error && <Problem error={inventories.error} />}
      {mutation.error && <Problem error={mutation.error} />}
      <DialogFooter>
        <Button type="button" variant="outline" onClick={onClose}>
          Cancel
        </Button>
        <Button type="submit" disabled={blocked || mutation.isPending}>
          {mutation.isPending ? 'Onboarding…' : 'Onboard'}
        </Button>
      </DialogFooter>
    </form>
  )
}

export function OnboardDialog({
  open,
  onOpenChange,
  instances,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  instances: string[]
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>Onboard cluster</DialogTitle>
          <DialogDescription>Add a cluster so ArgoCD can install addons on it.</DialogDescription>
        </DialogHeader>
        <Form instances={instances} onClose={() => onOpenChange(false)} />
      </DialogContent>
    </Dialog>
  )
}
