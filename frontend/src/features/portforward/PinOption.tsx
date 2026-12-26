import { Checkbox } from '@/components/ui/checkbox'

type Props = {
  checked: boolean
  onChange: (checked: boolean) => void
}

export function PinOption({ checked, onChange }: Props) {
  return (
    <label className="flex cursor-pointer items-start gap-2 text-sm text-foreground">
      <Checkbox className="mt-0.5" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      <span>
        Pin this forward
        <span className="block text-xs text-muted-foreground">
          Starts again whenever this context connects and follows Pod replacements.
        </span>
      </span>
    </label>
  )
}
