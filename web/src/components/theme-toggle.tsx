import { Monitor, Moon, Sun } from 'lucide-react'
import { useEffect, useState } from 'react'
import { applyTheme, getTheme, setTheme, watchSystemTheme, type Theme } from '@/lib/theme'
import { cn } from '@/lib/utils'

const OPTIONS: { value: Theme; label: string; icon: typeof Sun }[] = [
  { value: 'light', label: 'Light', icon: Sun },
  { value: 'dark', label: 'Dark', icon: Moon },
  { value: 'system', label: 'System', icon: Monitor },
]

export function ThemeToggle() {
  const [theme, setChoice] = useState<Theme>(getTheme)
  useEffect(() => {
    applyTheme(theme)
    return watchSystemTheme()
  }, [theme])
  return (
    <div role="group" aria-label="Theme" className="flex rounded-md border p-0.5">
      {OPTIONS.map(({ value, label, icon: Icon }) => (
        <button
          key={value}
          type="button"
          aria-label={label}
          aria-pressed={theme === value}
          title={label}
          onClick={() => {
            setTheme(value)
            setChoice(value)
          }}
          className={cn(
            'text-muted-foreground hover:text-foreground focus-visible:ring-ring/50 flex flex-1 items-center justify-center rounded-sm p-1.5 outline-none focus-visible:ring-3',
            theme === value && 'bg-muted text-foreground',
          )}
        >
          <Icon aria-hidden="true" className="size-4" />
        </button>
      ))}
    </div>
  )
}
