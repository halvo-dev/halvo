# @halvo/ws-types

TS types of the WebSocket console messages, generated from `contracts/ws/console.schema.json` by `go run ./tools/gen` (docs/architecture/05-frontend.md §2). Do not edit `src/` by hand.

The daemon validates every message; these types only describe them. String bounds (`…MinBytes`, `…MaxBytes`) are UTF-8 byte counts.
