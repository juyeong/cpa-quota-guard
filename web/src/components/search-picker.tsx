import { useState } from "react"
import { Check, ChevronsUpDown } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Command, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { cn } from "@/lib/utils"

export interface Choice {
  value: string
  label: string
  hint?: string
  keywords?: string[]
}

export function SearchPicker({ label, searchLabel, value, options, onSelect, disabled }: {
  label: string
  searchLabel: string
  value: string
  options: Choice[]
  onSelect: (value: string) => void
  disabled?: boolean
}) {
  const [open, setOpen] = useState(false)
  const selected = options.find((option) => option.value === value)
  return (
    <Popover open={open && !disabled} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button variant="outline" type="button" className="w-full min-w-0 justify-between" disabled={disabled} aria-label={selected ? `${label}: ${selected.label}` : label}>
          <span className="truncate">{selected?.label ?? label}</span>
          <ChevronsUpDown className="text-muted-foreground" aria-hidden="true" />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-(--radix-popover-trigger-width) max-w-(--radix-popover-content-available-width) p-0">
        <Command label={label}>
          <CommandInput aria-label={searchLabel} placeholder={`${searchLabel}…`} />
          <CommandList className="max-h-[min(18rem,calc(var(--radix-popover-content-available-height)-2.5rem))]">
            <CommandEmpty>No matches.</CommandEmpty>
            <CommandGroup>
              {options.map(({ value: id, label: optionLabel, hint, keywords }) => (
                <CommandItem key={id} value={id} keywords={[optionLabel, hint ?? "", ...keywords ?? []]} onSelect={() => { onSelect(id); setOpen(false) }}>
                  <Check aria-hidden="true" className={cn("self-start", id !== value && "opacity-0")} />
                  <span className="min-w-0 wrap-break-word">
                    {optionLabel}
                    {hint && <span className="block text-xs text-muted-foreground">{hint}</span>}
                  </span>
                </CommandItem>
              ))}
            </CommandGroup>
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}
