import { mergeProps } from "@base-ui/react/merge-props"
import { useRender } from "@base-ui/react/use-render"
import { cva, type VariantProps } from "class-variance-authority"
import { cn } from "cn"

/** DS-5: a badge is 12 px. Tones are ours (`neutral accent success warning danger`); the colours are the page's tokens. */
const badgeVariants = cva(
  "group/badge overflow-hidden rounded-sm border border-transparent text-xs font-medium transition-colors duration-fast [&>svg]:pointer-events-none [&>svg]:size-3 data-count:min-w-5 data-count:tabular-nums",
  {
    variants: {
      tone: {
        neutral: "bg-muted text-foreground",
        accent: "bg-primary-soft text-primary-ink",
        success: "bg-success-soft text-success",
        warning: "bg-notice-warning-bg text-notice-warning-ink",
        danger: "bg-error-soft text-error-ink",
      },
    },
    defaultVariants: {
      tone: "neutral",
    },
  }
)

function Badge({
  className,
  tone = "neutral",
  render,
  ...props
}: useRender.ComponentProps<"span"> & VariantProps<typeof badgeVariants>) {
  return useRender({
    defaultTagName: "span",
    props: mergeProps<"span">(
      {
        className: cn(badgeVariants({ tone }), className),
      },
      props
    ),
    render,
    state: {
      slot: "badge",
      tone,
    },
  })
}

export { Badge, badgeVariants }
