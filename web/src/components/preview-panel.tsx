import { Check, Copy } from 'lucide-react'
import { useId, useState } from 'react'
import type { components } from '@/api/schema'
import { toYaml } from '@/components/values-form'
import { Button } from '@/components/ui/button'

type Preview = components['schemas']['Preview']

function Code({ label, text }: { label: string; text: string }) {
  return (
    <pre
      role="region"
      aria-label={label}
      tabIndex={0}
      className="bg-muted/50 max-h-96 overflow-auto rounded-md border p-3 font-mono text-xs"
    >
      {text || '{}'}
    </pre>
  )
}

function CopyButton({ text, label }: { text: string; label: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      aria-label={label}
      onClick={() => {
        void navigator.clipboard?.writeText(text).then(() => setCopied(true))
      }}
    >
      {copied ? <Check aria-hidden="true" /> : <Copy aria-hidden="true" />}
      {copied ? 'Copied' : 'Copy'}
    </Button>
  )
}

// PreviewPanel shows what an install or update would do (D13): the final
// values, the ArgoCD Application, the Secrets that must exist, and warnings.
export function PreviewPanel({ preview, stale }: { preview: Preview; stale?: boolean }) {
  const title = useId()
  const secrets = preview.required_secrets ?? []
  const warnings = preview.warnings ?? []
  const application = toYaml(preview.application ?? {})
  return (
    <section aria-labelledby={title} className="flex flex-col gap-4 rounded-lg border p-4">
      <h2 id={title} className="text-lg font-semibold">
        Preview
      </h2>
      {stale && (
        <p className="text-muted-foreground text-sm">
          The values changed after this preview. Press Preview again to see the new result.
        </p>
      )}
      {warnings.length > 0 && (
        <div className="rounded-md bg-amber-50 p-3 text-sm text-amber-900 ring-1 ring-amber-600/25 ring-inset dark:bg-amber-500/10 dark:text-amber-200">
          <p className="font-medium">Warnings</p>
          <ul className="mt-1 list-disc pl-5">
            {warnings.map((w, i) => (
              <li key={i}>{w}</li>
            ))}
          </ul>
        </div>
      )}
      <div className="flex flex-col gap-2">
        <h3 className="text-sm font-medium">Required Secrets</h3>
        {secrets.length === 0 ? (
          <p className="text-muted-foreground text-sm">This version needs no Secrets.</p>
        ) : (
          <>
            <p className="text-muted-foreground text-xs">
              Make sure each Secret exists on the cluster. Tick it when you have checked.
            </p>
            <ul className="flex flex-col gap-1.5">
              {secrets.map((s) => (
                <li key={`${s.namespace}/${s.name}`} className="flex flex-wrap items-center gap-2">
                  <label className="flex items-center gap-2 text-sm">
                    <input type="checkbox" className="size-4" />
                    <span className="font-mono">
                      {s.namespace}/{s.name}
                    </span>
                  </label>
                  {(s.keys ?? []).length > 0 && (
                    <span className="text-muted-foreground font-mono text-xs">
                      {(s.keys ?? []).join(', ')}
                    </span>
                  )}
                </li>
              ))}
            </ul>
          </>
        )}
      </div>
      <div className="flex flex-col gap-2">
        <h3 className="text-sm font-medium">Merged values</h3>
        <Code label="Merged values" text={toYaml(preview.values ?? {})} />
      </div>
      <div className="flex flex-col gap-2">
        <div className="flex items-center justify-between gap-2">
          <h3 className="text-sm font-medium">Application</h3>
          <CopyButton text={application} label="Copy the Application" />
        </div>
        <Code label="Application" text={application} />
      </div>
    </section>
  )
}
