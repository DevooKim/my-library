import { ChevronDown } from 'lucide-react'
import type { ComponentProps } from 'react'

// Same height and chevron everywhere, whatever the phone draws for a bare select. A filter in use turns amber.
export function SelectBox({ active = false, children, ...props }: ComponentProps<'select'> & { active?: boolean }) {
  return <span className="select-box" data-active={active || undefined}>
    <select {...props}>{children}</select><ChevronDown size={16} aria-hidden="true" />
  </span>
}
