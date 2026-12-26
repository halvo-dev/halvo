// The one surface of every text field, select and textarea: the panel surface
// by day, the sunken night in dark, an edge of at least 3:1 (`--input`) and
// the shared 2 px focus ring on that edge.
const controlSurface =
  "rounded-md border border-input bg-card text-sm text-foreground transition-[border-color,box-shadow,background-color] outline-offset-0 hover:border-muted-foreground focus-visible:border-ring aria-invalid:border-destructive aria-invalid:outline-destructive dark:bg-subtle"

// TASK-0441: an unavailable control is a borderless `--muted` slab with a
// `--muted-foreground` value, opacity 1, no hover edge, in both themes
// (`dark:bg-subtle` above must not win when disabled). `Input` uses the same.
const unavailable =
  "disabled:cursor-not-allowed disabled:border-transparent disabled:bg-muted disabled:text-muted-foreground disabled:hover:border-transparent dark:disabled:bg-muted"

/**
 * A native `<select>` (or a button that opens a list). `select-chevron`
 * (styles.css) draws the arrow of a select in the theme's colour. 44 px on touch,
 * like `Input` and the buttons beside it.
 */
export const selectClass = `select-chevron h-10 w-full min-w-0 px-3 pointer-coarse:h-11 ${controlSurface} ${unavailable}`

// Read-only stays a bordered field (its value can be selected and copied) on
// the muted surface, in dark too.
export const textareaClass = `min-h-24 w-full min-w-0 px-3 py-2 ${controlSurface} placeholder:text-muted-foreground read-only:bg-muted read-only:text-muted-foreground dark:read-only:bg-muted ${unavailable}`
