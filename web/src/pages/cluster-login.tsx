import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useNavigate } from 'react-router'
import { api } from '@/api/client'
import { ApiError } from '@/api/errors'
import type { components } from '@/api/schema'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { EMPTY_KUBECONFIG, KubeconfigField, pickedContext } from '@/components/kubeconfig-field'
import { PemField } from '@/components/pem-field'
import { BOTH, TextField } from '@/components/text-field'
import { fromBase64, toBase64 } from '@/lib/kubeconfig'
import { MutationError, opHref, partlySaved, type Dialog } from './cluster-actions'

// Both dialogs keep a login in their state only. The parent mounts them when
// they open, so a close forgets it. Their mutations take no variables:
// TanStack Query keeps those in its cache.

type Cluster = components['schemas']['Cluster']
type Props = Dialog & { cluster: Cluster; etag: string; onPartlySaved: () => Promise<void> }

// The generated type of login material is an empty object.
type Material = Record<string, never>

const NOT_STORED = 'It is used for this request only and never stored.'

type Fields = {
  server: string
  ca: string
  caRef: string
  serverName: string
  proxyUrl: string
}

// CertFields are the certificate and key of a client-cert login.
function CertFields({
  cert,
  certKey,
  onCert,
  onKey,
}: {
  cert: string
  certKey: string
  onCert: (v: string) => void
  onKey: (v: string) => void
}) {
  return (
    <>
      <PemField label="Client certificate (PEM)" value={cert} onChange={onCert} />
      <PemField label="Client key (PEM)" value={certKey} onChange={onKey} hint={NOT_STORED} />
    </>
  )
}

const certMaterial = (cert: string, key: string) =>
  ({ cert_data: toBase64(cert), key_data: toBase64(key) }) as unknown as Material

// AddressDialog changes how ArgoCD reaches the cluster. The server builds the
// login again for the new address, so some logins must be given again.
export function AddressDialog({ cluster, etag, open, onOpenChange, onPartlySaved }: Props) {
  const navigate = useNavigate()
  const name = cluster.name ?? ''
  const strategy = cluster.auth_strategy
  const now = cluster.argocd_endpoint
  const initial: Fields = {
    server: now?.server ?? '',
    ca: fromBase64(now?.ca_data ?? ''),
    caRef: now?.ca_ref ?? '',
    serverName: now?.server_name ?? '',
    proxyUrl: now?.proxy_url ?? '',
  }
  const [kubeconfig, setKubeconfig] = useState(EMPTY_KUBECONFIG)
  const [token, setToken] = useState('')
  const [cert, setCert] = useState('')
  const [key, setKey] = useState('')
  // Only what the user typed. Then comes the kubeconfig, then the cluster.
  const [edits, setEdits] = useState<Partial<Fields>>({})
  const edit = (patch: Partial<Fields>) => setEdits((e) => ({ ...e, ...patch }))

  const found = pickedContext(kubeconfig)
  // A new CA takes the place of a ref, and a new ref the place of a CA.
  const ca = edits.ca ?? (edits.caRef ? '' : found?.caPem || initial.ca)
  const newCa = ca.trim() !== '' && ca !== initial.ca
  const fields: Fields = {
    server: edits.server ?? (found?.server || initial.server),
    ca,
    caRef: edits.caRef ?? (newCa ? '' : initial.caRef),
    serverName: edits.serverName ?? (found?.serverName || initial.serverName),
    proxyUrl: edits.proxyUrl ?? (found?.proxyUrl || initial.proxyUrl),
  }
  const same = (k: keyof Fields) => fields[k].trim() === initial[k].trim()
  const patch = {
    ...(same('server') ? {} : { server: fields.server.trim() }),
    ...(same('ca') ? {} : { ca_data: fields.ca.trim() === '' ? '' : toBase64(fields.ca) }),
    ...(same('caRef') ? {} : { ca_ref: fields.caRef.trim() }),
    ...(same('serverName') ? {} : { server_name: fields.serverName.trim() }),
    ...(same('proxyUrl') ? {} : { proxy_url: fields.proxyUrl.trim() }),
  }
  const nothing = Object.keys(patch).length === 0
  const bothCa = fields.ca.trim() !== '' && fields.caRef.trim() !== ''
  const badKubeconfig = kubeconfig.text.trim() !== '' && !found
  const halfCert = (cert.trim() === '') !== (key.trim() === '')
  const material =
    token.trim() !== ''
      ? ({ token: token.trim() } as unknown as Material)
      : cert.trim() !== '' && key.trim() !== ''
        ? certMaterial(cert, key)
        : undefined

  const mutation = useMutation({
    gcTime: 0,
    mutationFn: async () => {
      const { data } = await api.PATCH('/v1/clusters/{c}/argocd-endpoint', {
        params: { path: { c: name }, header: { 'If-Match': etag } },
        body: {
          argocd_endpoint: patch,
          ...(material ? { material } : {}),
          ...(found ? { access: { kubeconfig: found.payload } } : {}),
        },
      })
      return data?.operation.id ?? ''
    },
    onSuccess: (id) => void navigate(opHref(id)),
    onError: (e) => (partlySaved(e) ? onPartlySaved() : undefined),
  })
  const refused = mutation.error instanceof ApiError && mutation.error.status === 422

  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title="Change address"
      description="ArgoCD checks the new address before it saves it. An address that it cannot reach changes nothing."
      confirmLabel="Change address"
      pending={
        fields.server.trim() === '' || bothCa || badKubeconfig || halfCert || mutation.isPending
      }
      onConfirm={() => mutation.mutate()}
    >
      <div className="flex flex-col gap-4">
        {strategy === 'serviceaccount-token' && (
          <KubeconfigField
            value={kubeconfig}
            onChange={setKubeconfig}
            hint={`Needed when the cluster was onboarded with a pasted kubeconfig. It fills the fields below. ${NOT_STORED}`}
          />
        )}
        <TextField
          label="Server for ArgoCD"
          type="url"
          value={fields.server}
          onChange={(server) => edit({ server })}
        />
        <PemField label="CA certificate (PEM)" value={fields.ca} onChange={(ca) => edit({ ca })} />
        <TextField
          label="CA ref"
          hint={bothCa ? BOTH : 'In place of a CA certificate.'}
          value={fields.caRef}
          onChange={(caRef) => edit({ caRef })}
          mono
        />
        <TextField
          label="Server name (optional)"
          value={fields.serverName}
          onChange={(serverName) => edit({ serverName })}
        />
        <TextField
          label="Proxy URL (optional)"
          value={fields.proxyUrl}
          onChange={(proxyUrl) => edit({ proxyUrl })}
        />
        {strategy === 'provided-token' && (
          <TextField
            label="Token"
            type="password"
            hint={`Needed when the token of this cluster was pasted. Leave it empty when it comes from a ref. ${NOT_STORED}`}
            value={token}
            onChange={setToken}
          />
        )}
        {strategy === 'client-cert' && !now?.client_cert_ref && (
          <CertFields cert={cert} certKey={key} onCert={setCert} onKey={setKey} />
        )}
        {nothing && (
          <p className="text-muted-foreground text-xs">
            Nothing changed yet. This sends the current address again, which also finishes a cleanup
            that failed.
          </p>
        )}
        {mutation.error && <MutationError error={mutation.error} />}
        {refused && (material !== undefined || found !== null) && (
          <p className="text-sm">Use refs when an approval rule holds this change.</p>
        )}
      </div>
    </ConfirmDialog>
  )
}

// canChangeLogin: serviceaccount-token has Rotate token, and exec is API only.
export const canChangeLogin = (c: Cluster) =>
  c.auth_strategy === 'provided-token' || c.auth_strategy === 'client-cert'

// LoginDialog gives ArgoCD a new token, or a new certificate and key.
export function LoginDialog({
  cluster,
  etag,
  open,
  onOpenChange,
  onPartlySaved,
  onChanged,
}: Props & { onChanged: () => void }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const name = cluster.name ?? ''
  const isToken = cluster.auth_strategy === 'provided-token'
  const [token, setToken] = useState('')
  const [tokenRef, setTokenRef] = useState('')
  const [cert, setCert] = useState('')
  const [key, setKey] = useState('')
  const hasToken = token.trim() !== ''
  const hasRef = tokenRef.trim() !== ''
  const ready = isToken ? hasToken !== hasRef : cert.trim() !== '' && key.trim() !== ''

  const mutation = useMutation({
    gcTime: 0,
    // It returns the id of the Operation, when there is one.
    mutationFn: async () => {
      const params = { path: { c: name }, header: { 'If-Match': etag } }
      if (!isToken && cluster.argocd_endpoint?.client_cert_ref) {
        // The server takes a ref or material, so the ref goes in the same call.
        const { data } = await api.PATCH('/v1/clusters/{c}/argocd-endpoint', {
          params,
          body: { argocd_endpoint: { client_cert_ref: '' }, material: certMaterial(cert, key) },
        })
        return data?.operation.id ?? ''
      }
      const body = !isToken
        ? { material: certMaterial(cert, key) }
        : hasRef
          ? { config: { token_ref: tokenRef.trim() } as unknown as Material }
          : // The empty config removes a stored token_ref.
            { config: {}, material: { token: token.trim() } as unknown as Material }
      await api.PUT('/v1/clusters/{c}/argocd-auth', { params, body })
      return ''
    },
    onSuccess: async (id) => {
      if (id) {
        void navigate(opHref(id))
        return
      }
      await client.invalidateQueries({ queryKey: ['cluster', name] })
      onOpenChange(false)
      onChanged()
    },
    onError: (e) => (partlySaved(e) ? onPartlySaved() : undefined),
  })

  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title="Change login"
      description="This changes how ArgoCD logs in to the cluster."
      confirmLabel="Change login"
      pending={!ready || mutation.isPending}
      onConfirm={() => mutation.mutate()}
    >
      <div className="flex flex-col gap-4">
        {isToken ? (
          <>
            <TextField
              label="Token"
              type="password"
              hint={NOT_STORED}
              value={token}
              onChange={setToken}
            />
            <TextField
              label="Token ref"
              hint={
                hasToken && hasRef
                  ? BOTH
                  : 'In place of a pasted token, for example k8s-secret://ns/name/token.'
              }
              value={tokenRef}
              onChange={setTokenRef}
              mono
            />
          </>
        ) : (
          <CertFields cert={cert} certKey={key} onCert={setCert} onKey={setKey} />
        )}
        {mutation.error && <MutationError error={mutation.error} />}
      </div>
    </ConfirmDialog>
  )
}
