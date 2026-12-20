import { Button as ButtonPrimitive } from "@base-ui/react/button"
import { cva, type VariantProps } from "class-variance-authority"
import { cn } from "cn"

const disabledSolid = "disabled:bg-muted disabled:text-muted-foreground disabled:opacity-100 aria-disabled:bg-muted aria-disabled:text-muted-foreground aria-disabled:hover:bg-muted"

/**
 * a variant with a resting cue is a fill (`default`, `secondary`, `destructive`) or a border (`outline`); `ghost` and `link`
 * have none and are for icon buttons, header actions and text under a message. Sizes: `default` follows the surface (regular or
 * compact, ui.css), `sm` is compact whatever the surface, `icon` is the icon button of the surface and `icon-sm` the compact one.
 */
const buttonVariants = cva(
  "group/button rounded-md border border-transparent bg-clip-padding text-sm font-medium transition-colors duration-fast select-none active:not-aria-[haspopup]:translate-y-px disabled:pointer-events-none disabled:opacity-50 aria-invalid:border-destructive aria-invalid:ring-3 aria-invalid:ring-destructive/20 dark:aria-invalid:border-destructive/50 dark:aria-invalid:ring-destructive/40 [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
  {
    variants: {
      variant: {
        default: `bg-primary text-primary-foreground hover:bg-primary/90 ${disabledSolid}`,
        outline:
          "border-border bg-background shadow-xs hover:bg-accent hover:text-foreground aria-expanded:bg-accent aria-expanded:text-foreground dark:border-dark-control-fill dark:bg-dark-control-fill/30 dark:hover:bg-dark-control-fill/50",
        secondary:
          "bg-secondary text-secondary-foreground hover:bg-accent aria-expanded:bg-secondary aria-expanded:text-secondary-foreground",
        ghost:
          "hover:bg-accent hover:text-foreground aria-expanded:bg-accent aria-expanded:text-foreground data-[current=true]:bg-primary-soft data-[current=true]:text-primary-ink data-[current=true]:hover:bg-primary-soft data-[current=true]:hover:text-primary-ink",
        destructive:
          `bg-error-solid text-on-solid hover:bg-error-solid/90 ${disabledSolid}`,
        link: "text-primary-ink underline underline-offset-4 hover:no-underline",
      },
      size: {
        // The size, and the layout of the label and icon, are in the base layer (shadcn.css), so a screen that has not been rebuilt yet can still place its own button.
        default: "",
        sm: "",
        lg: "",
        icon: "",
        "icon-sm": "",
      },
    },
    defaultVariants: {
      variant: "default",
      size: "default",
    },
  }
)

function Button({
  className,
  variant = "default",
  size = "default",
  ...props
}: ButtonPrimitive.Props & VariantProps<typeof buttonVariants>) {
  return (
    <ButtonPrimitive
      data-slot="button"
      data-variant={variant}
      data-size={size}
      className={cn(buttonVariants({ variant, size, className }))}
      {...props}
    />
  )
}

export { Button, buttonVariants }
