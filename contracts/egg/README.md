# contracts/egg/

See [../README.md](../README.md). The egg templating contract of SPEC-0002 (§ Behavior 2, § Contract delta → Templating):

| File | Content |
|---|---|
| `template.yaml` | placeholder grammar, the key allowlist (the whole template context, S-05), limits, `base_env` and `reserved_env` |
| `template-vectors.yaml` | conformance vectors that the panel validator and the daemon renderer both run (D2) |

The egg definition itself is the `EggDefinition` schema in `../openapi/panel.yaml` (D1); `tools/gen` emits its standalone JSON Schema 2020-12 form as `gen/egg/egg.v1.schema.json`. `tools/gen` validates both files here and generates `gen/egg` (Go) and `web/api-client/src/egg.ts` (TS). The allowlist reaches code only through `template.yaml`.
