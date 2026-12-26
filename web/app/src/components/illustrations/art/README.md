# Illustration files

The scenes of `docs/design/illustrations.md` (motifs, brief and frame are
described there). Generated with ChatGPT through Codex on 2026-12-25 from the
Alpenglow panorama, picked by hand.

- `<name>.webp` is the 1x file, `<name>@2x.webp` the 2x file. PNG and AVIF work
  too; the app offers every format it finds. The build does not convert.
- 3:2. `wizard-done`, `not-found`, `error`, `maintenance`: 600x400 and
  1200x800. `empty-servers`, `empty-nodes`, `empty-backups`: 400x267 and
  800x533. At most 60 kB per 2x file.
- If a file is missing, the app shows the symbol tile of `../relief-vignette.tsx`
  instead.

`hero-signin` (an older picture) is not shown anywhere: the panorama
(`../panorama.tsx`) replaced it.
