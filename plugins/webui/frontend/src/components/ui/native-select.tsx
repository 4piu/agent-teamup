import * as React from "react"
import { cn } from "cn"
import { ChevronDownIcon } from "lucide-react"

type NativeSelectProps = React.ComponentProps<"select"> & {
  /** The select's look (`size` stays the native number of visible rows). */
  density?: "sm" | "default"
  /** For the box around the select; `className` goes to the select itself, as the kit's Select always took it. */
  wrapperClassName?: string
}

function NativeSelect({
  className,
  wrapperClassName,
  density = "default",
  ...props
}: NativeSelectProps) {
  return (
    <div
      className={cn(
        "group/native-select relative w-fit max-w-full has-[select:disabled]:opacity-50",
        wrapperClassName
      )}
      data-slot="native-select-wrapper"
      data-size={density}
    >
      <select
        data-slot="native-select"
        data-size={density}
        className={cn("appearance-none rounded-md border border-input bg-background text-foreground text-sm shadow-xs transition-colors duration-fast focus:border-ring select-none selection:bg-primary selection:text-primary-foreground placeholder:text-muted-foreground disabled:pointer-events-none disabled:cursor-not-allowed aria-invalid:border-destructive aria-invalid:ring-3 aria-invalid:ring-destructive/20 data-[size=sm]:h-7 dark:bg-dark-control-fill/30 dark:hover:bg-dark-control-fill/50 dark:aria-invalid:border-destructive/50 dark:aria-invalid:ring-destructive/40", className)}
        {...props}
      />
      <ChevronDownIcon className="pointer-events-none absolute top-1/2 right-2.5 size-4 -translate-y-1/2 text-muted-foreground select-none" aria-hidden="true" data-slot="native-select-icon" />
    </div>
  )
}

function NativeSelectOption({
  className,
  ...props
}: React.ComponentProps<"option">) {
  return (
    <option
      data-slot="native-select-option"
      className={cn("bg-popover text-popover-foreground", className)}
      {...props}
    />
  )
}

function NativeSelectOptGroup({
  className,
  ...props
}: React.ComponentProps<"optgroup">) {
  return (
    <optgroup
      data-slot="native-select-optgroup"
      className={cn("bg-popover text-popover-foreground", className)}
      {...props}
    />
  )
}

export { NativeSelect, NativeSelectOptGroup, NativeSelectOption }
