/**
 * The look of a strip of tabs (the shadcn tabs part's `line` look, sized by the surface). The kit's Tabs (`ui/tabs.tsx`) keep their own
 * selection and panels, so they use these classes and not the part's Base UI state: an underline under the selected tab.
 */
const tabStripClass = "group/tabs-list flex w-full items-center gap-2 border-b border-border text-muted-foreground"
const tabClass = "relative inline-flex min-h-control items-center justify-center gap-1.5 rounded-md border border-transparent px-2 text-sm font-medium whitespace-nowrap text-muted-foreground transition-colors duration-fast hover:text-foreground focus-visible:z-base focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-50 aria-selected:text-foreground [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4 after:absolute after:inset-x-0 after:bottom-0 after:h-0.5 after:bg-primary after:opacity-0 after:transition-opacity aria-selected:after:opacity-100"

export { tabStripClass, tabClass }
