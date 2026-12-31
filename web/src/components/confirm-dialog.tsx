import { useId, useState, type ReactNode } from 'react'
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

type Props = {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description: ReactNode
  confirmLabel: string
  onConfirm: () => void
  // The user must type this text before the button works.
  typeToConfirm?: string
  destructive?: boolean
  pending?: boolean
  children?: ReactNode
}

export function ConfirmDialog(props: Props) {
  const { open, onOpenChange } = props
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto">
        {/* The key resets the typed text each time the dialog opens. */}
        <Body {...props} key={String(open)} />
      </DialogContent>
    </Dialog>
  )
}

function Body({
  onOpenChange,
  title,
  description,
  confirmLabel,
  onConfirm,
  typeToConfirm,
  destructive,
  pending,
  children,
}: Props) {
  const [typed, setTyped] = useState('')
  const id = useId()
  const ready = (typeToConfirm === undefined || typed === typeToConfirm) && !pending
  return (
    <>
      <DialogHeader>
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription>{description}</DialogDescription>
      </DialogHeader>
      {children}
      {typeToConfirm !== undefined && (
        <div className="flex flex-col gap-1.5">
          <label htmlFor={id} className="text-sm font-medium">
            Type <span className="font-mono">{typeToConfirm}</span> to confirm
          </label>
          <Input
            id={id}
            autoComplete="off"
            value={typed}
            onChange={(e) => setTyped(e.target.value)}
            className="font-mono"
          />
        </div>
      )}
      <DialogFooter>
        <Button variant="outline" onClick={() => onOpenChange(false)}>
          Cancel
        </Button>
        <Button
          variant={destructive ? 'destructive' : 'default'}
          disabled={!ready}
          onClick={onConfirm}
        >
          {confirmLabel}
        </Button>
      </DialogFooter>
    </>
  )
}
