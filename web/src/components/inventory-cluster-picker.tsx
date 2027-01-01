import { useQuery } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { api } from '@/api/client'
import type { components } from '@/api/schema'
import { matches } from '@/components/filter-box'
import { Problem } from '@/components/problem'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'

export type InventoryCluster = components['schemas']['InventoryCluster']

// More rows than this make the page slow, and nobody reads them.
const SHOWN = 100

const pairs = (c: InventoryCluster) => Object.entries(c.labels).map(([k, v]) => `${k}=${v}`)

// An onboarding that stopped is sent again, and an offboarded name is free.
const FREE = ['', 'ONBOARDING', 'OFFBOARDED']
const problemOf = (c: InventoryCluster) =>
  c.error || (FREE.includes(c.state) ? '' : 'In runtime-manager already')

// InventoryClusterPicker lists the clusters that an inventory has now, and lets the
// user choose one. onPaste leaves the inventory when it cannot be read.
export function InventoryClusterPicker({
  inventory,
  value,
  onChange,
  onPaste,
}: {
  inventory: string
  value: InventoryCluster | null
  onChange: (c: InventoryCluster) => void
  onPaste: () => void
}) {
  const id = useId()
  const [find, setFind] = useState('')
  // Each read calls the inventory, so nothing reads it again on its own.
  const q = useQuery({
    queryKey: ['inventory-clusters', inventory],
    queryFn: async () =>
      (await api.GET('/v1/inventories/{i}/clusters', { params: { path: { i: inventory } } })).data
        ?.items ?? [],
    gcTime: 0,
    staleTime: Infinity,
    retry: false,
  })
  if (q.error) {
    return (
      <div className="flex flex-col items-start gap-2">
        <Problem error={q.error} onRetry={() => void q.refetch()} />
        <Button type="button" variant="outline" size="sm" onClick={onPaste}>
          Paste a kubeconfig
        </Button>
      </div>
    )
  }
  if (!q.data)
    return <Skeleton aria-busy="true" aria-label="Reading the clusters" className="h-24" />
  if (q.data.length === 0) return <p className="text-sm">This inventory has no clusters.</p>

  const found = q.data.filter((c) => matches(find, c.name, c.server, ...pairs(c)))
  return (
    <fieldset className="m-0 flex min-w-0 flex-col gap-1.5 border-0 p-0">
      <legend className="mb-1.5 text-sm font-medium">Cluster</legend>
      <label htmlFor={`${id}-find`} className="sr-only">
        Find a cluster
      </label>
      <Input
        id={`${id}-find`}
        type="search"
        placeholder="Find by name, label or server"
        autoComplete="off"
        value={find}
        onChange={(e) => setFind(e.target.value)}
        // Enter would send the form.
        onKeyDown={(e) => e.key === 'Enter' && e.preventDefault()}
      />
      {found.length === 0 ? (
        <p className="text-sm">No cluster matches.</p>
      ) : (
        <ul className="flex max-h-56 flex-col overflow-y-auto rounded-md border">
          {found.slice(0, SHOWN).map((c, i) => {
            const problem = problemOf(c)
            return (
              <li key={c.name} className="border-b last:border-b-0">
                <label
                  className={`flex items-start gap-2 px-3 py-2 text-sm ${problem ? 'opacity-70' : 'hover:bg-muted cursor-pointer'}`}
                >
                  <input
                    type="radio"
                    name={id}
                    className="mt-1"
                    aria-labelledby={`${id}-n${i}`}
                    aria-describedby={`${id}-d${i}`}
                    disabled={problem !== ''}
                    checked={value?.name === c.name}
                    onChange={() => onChange(c)}
                  />
                  <span className="flex min-w-0 flex-col gap-0.5">
                    <span id={`${id}-n${i}`} className="font-mono font-medium break-all">
                      {c.name}
                    </span>
                    <span id={`${id}-d${i}`} className="flex flex-col gap-1 text-xs">
                      <span className="text-muted-foreground font-mono break-all">{c.server}</span>
                      {pairs(c).length > 0 && (
                        <span className="flex flex-wrap gap-1">
                          {pairs(c).map((p) => (
                            <span key={p} className="bg-muted rounded px-1.5 py-0.5 font-mono">
                              {p}
                            </span>
                          ))}
                        </span>
                      )}
                      {problem && <span>{problem}</span>}
                    </span>
                  </span>
                </label>
              </li>
            )
          })}
        </ul>
      )}
      {found.length > SHOWN && (
        <p className="text-muted-foreground text-xs">
          These are the first {SHOWN} of {found.length}. Type to find another one.
        </p>
      )}
      {value && (
        <p role="status" className="text-sm">
          Chosen: {value.name}
        </p>
      )}
    </fieldset>
  )
}
