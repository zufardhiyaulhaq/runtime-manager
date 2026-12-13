import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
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
import { NativeSelect } from '@/components/native-select'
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

type OnboardRequest = components['schemas']['OnboardRequest']
type Inventory = components['schemas']['InventoryStatus']

const NAME_PATTERN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/
const BUILTIN = 'builtin'
const STRATEGIES = ['serviceaccount-token', 'provided-token'] as const
type Strategy = (typeof STRATEGIES)[number]

function buildRequest(f: {
  name: string
  inventory: string
  argocd: string
  meta: ClusterMeta
  server: string
  caRef: string
  serverName: string
  proxyUrl: string
  certRef: string
  strategy: Strategy
  kubeconfigRef: string
  saNamespace: string
  saName: string
  clusterRole: string
  tokenRef: string
}): OnboardRequest {
  const config: Record<string, string> = {}
  const set = (k: string, v: string) => {
    const t = text(v)
    if (t) config[k] = t
  }
  if (f.strategy === 'serviceaccount-token') {
    set('namespace', f.saNamespace)
    set('name', f.saName)
    set('cluster_role', f.clusterRole)
  } else {
    set('token_ref', f.tokenRef)
  }
  const req: OnboardRequest = {
    name: f.name.trim(),
    inventory: f.inventory,
    argocd_instance: f.argocd,
    auth: {
      strategy: f.strategy,
      // The generated type for config is an empty object. It takes string fields.
      ...(Object.keys(config).length > 0 ? { config: config as Record<string, never> } : {}),
    },
  }
  if (f.strategy === 'serviceaccount-token' && text(f.kubeconfigRef)) {
    // The server defaults access.provider to inline.
    req.access = { kubeconfig_ref: text(f.kubeconfigRef) } as OnboardRequest['access']
  }
  // With an inventory, env, provider, labels and endpoint come from it.
  // Sending them is a 400.
  if (f.inventory === BUILTIN) {
    Object.assign(req, metaRequest(f.meta))
    req.argocd_endpoint = {
      server: f.server.trim(),
      ...(text(f.caRef) ? { ca_ref: text(f.caRef) } : {}),
      ...(text(f.serverName) ? { server_name: text(f.serverName) } : {}),
      ...(text(f.proxyUrl) ? { proxy_url: text(f.proxyUrl) } : {}),
      ...(text(f.certRef) ? { client_cert_ref: text(f.certRef) } : {}),
    }
  }
  return req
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
  const [server, setServer] = useState('')
  const [caRef, setCaRef] = useState('')
  const [serverName, setServerName] = useState('')
  const [proxyUrl, setProxyUrl] = useState('')
  const [certRef, setCertRef] = useState('')
  const [strategy, setStrategy] = useState<Strategy>('serviceaccount-token')
  const [kubeconfigRef, setKubeconfigRef] = useState('')
  const [saNamespace, setSaNamespace] = useState('')
  const [saName, setSaName] = useState('')
  const [clusterRole, setClusterRole] = useState('')
  const [tokenRef, setTokenRef] = useState('')

  const names = (inventories.data ?? []).map((i) => i.name)
  const chosen = inventory ?? names[0] ?? BUILTIN
  const nameBad = name !== '' && (name.length > 63 || !NAME_PATTERN.test(name))

  const mutation = useMutation({
    mutationFn: async (body: OnboardRequest) => {
      const { data } = await api.POST('/v1/clusters', { body })
      return data
    },
    onSuccess: (_data, body) => {
      void qc.invalidateQueries({ queryKey: ['list', '/v1/clusters'] })
      void qc.invalidateQueries({ queryKey: ['summary'] })
      onClose()
      void navigate(`/clusters/${encodeURIComponent(body.name)}`)
    },
  })

  function submit(e: FormEvent) {
    e.preventDefault()
    mutation.mutate(
      buildRequest({
        name,
        inventory: chosen,
        argocd,
        meta,
        server,
        caRef,
        serverName,
        proxyUrl,
        certRef,
        strategy,
        kubeconfigRef,
        saNamespace,
        saName,
        clusterRole,
        tokenRef,
      }),
    )
  }

  return (
    <form onSubmit={submit} className="flex flex-col gap-4" noValidate>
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

      {chosen === BUILTIN && (
        <>
          <ClusterFields value={meta} onChange={setMeta} />
          <Field label="API server URL">
            {(id) => (
              <Input
                id={id}
                type="url"
                placeholder="https://k8s.example.com:6443"
                value={server}
                onChange={(e) => setServer(e.target.value)}
              />
            )}
          </Field>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="CA ref (optional)">
              {(id) => <Input id={id} value={caRef} onChange={(e) => setCaRef(e.target.value)} />}
            </Field>
            <Field label="Server name (optional)">
              {(id) => (
                <Input id={id} value={serverName} onChange={(e) => setServerName(e.target.value)} />
              )}
            </Field>
            <Field label="Proxy URL (optional)">
              {(id) => (
                <Input id={id} value={proxyUrl} onChange={(e) => setProxyUrl(e.target.value)} />
              )}
            </Field>
            <Field label="Client cert ref (optional)">
              {(id) => (
                <Input id={id} value={certRef} onChange={(e) => setCertRef(e.target.value)} />
              )}
            </Field>
          </div>
        </>
      )}

      <Field label="Auth strategy">
        {(id) => (
          <NativeSelect
            id={id}
            value={strategy}
            onChange={(e) => setStrategy(e.target.value as Strategy)}
          >
            {STRATEGIES.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </NativeSelect>
        )}
      </Field>
      {strategy === 'serviceaccount-token' ? (
        <>
          <Field
            label="Kubeconfig ref"
            hint="A credential ref, for example k8s-secret://ns/name/key."
          >
            {(id) => (
              <Input
                id={id}
                value={kubeconfigRef}
                onChange={(e) => setKubeconfigRef(e.target.value)}
                className="font-mono"
              />
            )}
          </Field>
          <div className="grid gap-4 sm:grid-cols-3">
            <Field label="ServiceAccount namespace (optional)">
              {(id) => (
                <Input
                  id={id}
                  value={saNamespace}
                  onChange={(e) => setSaNamespace(e.target.value)}
                />
              )}
            </Field>
            <Field label="ServiceAccount name (optional)">
              {(id) => <Input id={id} value={saName} onChange={(e) => setSaName(e.target.value)} />}
            </Field>
            <Field label="Cluster role (optional)">
              {(id) => (
                <Input
                  id={id}
                  value={clusterRole}
                  onChange={(e) => setClusterRole(e.target.value)}
                />
              )}
            </Field>
          </div>
        </>
      ) : (
        <Field label="Token ref" hint="A credential ref, for example k8s-secret://ns/name/token.">
          {(id) => (
            <Input
              id={id}
              value={tokenRef}
              onChange={(e) => setTokenRef(e.target.value)}
              className="font-mono"
            />
          )}
        </Field>
      )}
      <p className="text-muted-foreground text-xs">
        Pasting a kubeconfig, token or key is only possible through the API. The UI takes credential
        refs only.
      </p>

      {inventories.error && <Problem error={inventories.error} />}
      {mutation.error && <Problem error={mutation.error} />}
      <DialogFooter>
        <Button type="button" variant="outline" onClick={onClose}>
          Cancel
        </Button>
        <Button type="submit" disabled={mutation.isPending}>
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
