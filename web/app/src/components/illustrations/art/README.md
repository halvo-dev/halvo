# Illustration files (layer B)

Drop the raster illustrations of `docs/design/illustrations.md` here. The
build picks them up by name; no code change is needed.

- `<name>.png` (or `.webp` / `.avif`) is the 1x file, `<name>@2x.<ext>` the 2x file.
- Names: `hero-signin`, `wizard-done`, `empty-servers`, `empty-backups`,
  `empty-nodes`, `not-found`, `error`, `maintenance`.
- Offer AVIF and WebP next to the PNG for smaller downloads; the app lists
  every format it finds as a `<source>`.

Until a file is here, the app shows the code-native relief vignette in its
place. `hero-signin` is no longer shown anywhere: the panorama
(`../panorama.tsx`) replaced it.
