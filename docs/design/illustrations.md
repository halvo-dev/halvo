# Illustrations

Status: in use since 2026-12-25 (Alpenglow). One world: the panorama behind
sign-in, setup and the dashboard, and seven small scenes from the same evening
for status pages, the finished setup and three empty lists. The scenes were
generated with ChatGPT through Codex on 2026-12-25, with the panorama as style
and character reference, and picked by hand. Nothing is taken from the web.

## The panorama (Alpenglow)

The fox above the valley at dusk, `src/assets/alpenglow/valley-*.webp` (3:1, in
960, 1448 and 2172 px). It shows on the dashboard, on sign-in and on the setup
and small auth pages, nowhere else: admin forms, files, logs and the console
stay calm. Code: `components/illustrations/panorama.tsx` and `panorama.css`.

- `<PanoramaBanner className? children />`: the dashboard's rounded panel. The
  children sit on the scrimmed left side. The panel is dark in every theme (it
  scopes the `dark` tokens), so its content uses the normal token classes.
- `<PanoramaScene crop? />`: the fixed full-page ground. `sign-in` is the fox,
  on phones in a lower band above the tall sign-in card; `fox` is the same
  picture larger (second factor); `calm` is the mountain side of the picture
  with a stronger scrim (setup, password reset, account setup, recovery).
- `.panorama-card`: the card on the scene, dark glass at night and paper by day.

Rules:

- The picture is decorative: `alt=""`, never the only carrier of a message.
  Its box has a fixed size and its own ground colour, so nothing shifts and the
  text stays readable while it loads or when it is missing.
- Text on the picture needs 4.5:1 against the rendered pixels at the worst
  place, at 320, 390, 768, 1024, 1440 and 1920 px, with the longest German
  text. Sample the pixels after changing a crop, a scrim or the picture. The
  scrim and the content width (58 %, on phones 75 %) belong together.
- Klarsicht puts the banner text on a solid ground and dims the scene; forced
  colours drop the picture.
- `sizes` understates the width on phones on purpose, so a 3x screen loads the
  1448 px file.

## Principles (research summary)

- Illustration supports the message, it does not replace it (Atlassian
  illustration guidelines). Every illustrated empty state still says what will
  appear, why it matters and what to do next (SaaSUI, Userpilot).
- Do not force a big illustration into every empty state, and do not reuse one
  generic picture with "Nothing here yet" everywhere (SaaSFrame). Big
  illustrations only where the user has time: first run, sign-in, wizard,
  error pages. Small spot illustrations for empty lists. Dense pages (tables,
  console) stay unillustrated.
- Real products (Mobbin, 2026): Stripe, Snowflake and Sweatpals use icon-sized
  marks in dark empty states; Shopify and hilos use one small, on-brand spot
  illustration with a single action. That is the scale Halvo should use.
- One world, one hand: every scene is another moment of the panorama's evening,
  with the same fox. `wizard-done` is the same evening, a little earlier.
  A picture that looks like it came from another set does
  not go in.
- The scenes are the same in both themes, framed like the dashboard
  banner. The page around them changes, the picture does not.
- The text outweighs the picture. In an empty list the scene stays at 180 px
  (144 px on phones) beside or above the message, and the action keeps its place.

## The scenes

`<Illustration name fallback className? />` shows a scene as a framed picture:
3:2, 15 px radius (`rounded-xl`), a hairline in the night colour, no shadow. The
box is reserved before the file arrives. Files: WebP in
`web/app/src/components/illustrations/art/`, at most 60 kB per 2x file.

| Name | Where | 1x / 2x | Motif |
|---|---|---|---|
| `not-found` | 404 page | 600x400 / 1200x800 | the fox sits where a forest path ends in tall grass |
| `error` | error page | 600x400 / 1200x800 | the fox waits at a footbridge with planks missing |
| `maintenance` | error page while the panel reports maintenance | 600x400 / 1200x800 | the fox sleeps by a small campfire under a rock |
| `wizard-done` | setup complete | 600x400 / 1200x800 | sunset over a sea of mist, the fox on a summit rock |
| `empty-servers` | no servers | 400x267 / 800x533 | the fox looks across an empty plain |
| `empty-nodes` | no nodes | 400x267 / 800x533 | the fox looks up at an unlit signal beacon |
| `empty-backups` | no backups | 400x267 / 800x533 | the fox looks into an empty rock shelter |

`hero-signin` is still in the folder but shown nowhere since the panorama.

- Decorative: `alt=""`, lazy, never the only carrier of a message. If a file
  is missing or fails to load, the symbol tile takes its place (the status
  pages then show their text alone).
- Klarsicht keeps the scenes as they are: no text sits on them and the frame
  separates them from the page. Forced colours drop them.

### Symbol tiles

Schedules, databases, subusers, users and searches without results use a plain
map symbol in a quiet 56 px tile (`ReliefVignette`, through
`EmptyState vignette="..."`): waypoint flag, cairn, shared trail, huts, survey
mark. The contour rings around the symbols went with the contour backdrop: next
to the scenes they looked like a second style.

### Brief for a new scene

Give the generator the panorama and one approved fox scene as references, ask
for landscape 3:2, and describe:

- World: another moment of the same evening, painted by the same hand.
- Fox: natural slender proportions, pale cream-grey coat, orange-red inner
  ears, large pale tail, dark lower legs, small dark eye, closed calm mouth, in
  profile or three-quarter view. It sits, walks, lies or looks. It never stands
  upright, holds things, smiles, wears clothes or looks into the camera.
- Drawing: painterly flat shapes with crisp edges, few layered planes, little
  detail in the foreground.
- Light: one low source near the horizon with an apricot rim light, the rest
  deep teal and ink blue (`#07141f` to `#17394a`). Apricot (`#ffa575`) covers
  less than a sixth of the picture.
- Composition: one idea that reads at 280 px, one fox at 25 to 40 % of the
  height and at least 8 % away from the edges, at most one object. Vary the
  viewpoint and the pose.
- Never: text, symbols, logos, UI, people, other animals, game references,
  particles, sparkles, magic light, lens flare, neon, purple or magenta, glossy
  3D, vignette frames, cut-out shapes, contour lines, low-poly facets.

Check each result for anatomy, light direction and artefacts, and at its real
size in both themes. The ground has to read as ground, and the rim light has to
come from the bright side.

### Adding or replacing a file

Convert the 3:2 PNG to both sizes and put `<name>.webp` and `<name>@2x.webp`
into `art/`. The build picks them up by name (Vite `import.meta.glob`) and does
not convert anything. The sizes above are in `illustration-model.ts`.

```bash
cwebp -preset drawing -m 6 -sharp_yuv -af -q 86 -resize 1200 800 not-found.png -o not-found@2x.webp
cwebp -preset drawing -m 6 -sharp_yuv -af -q 86 -resize 600 400 not-found.png -o not-found.webp
```

Lower `-q` until the 2x file is at most 60 kB, then look for banding in the dark
sky.

## Live details

The dashboard relief rings fade between readings (200 ms per ring, 30 ms apart,
colour and opacity only). A state mark that changes on screen settles in once (180 ms, opacity and a
0.9 to 1 scale; first renders never animate). The console header shows a thin
elevation profile of the recent CPU samples
(`features/console/cpu-profile.tsx`).

## Sources

- Atlassian Design System, Illustrations: https://atlassian.design/foundations/illustrations
- SaaSFrame, empty state patterns and examples: https://www.saasframe.io/patterns/empty-state
- SaaSUI, SaaS empty state examples: https://www.saasui.design/blog/saas-empty-state-examples
- Userpilot, empty states in SaaS: https://userpilot.com/blog/empty-state-saas/
- Mobbin references: Stripe, Snowflake, hilos, Sweatpals, Shopify (dark/empty states)
