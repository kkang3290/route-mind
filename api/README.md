# Administration contract

`admin.openapi.yaml` is JSON-form YAML (OpenAPI 3.1), generated from the Go JSON
DTOs and explicit HTTP operation definitions in `internal/controlplane/contract.go`.
Do not edit the generated file or `web/src/api/schema.d.ts` directly.

Regenerate from the repository root:

```sh
go run ./cmd/admin-contract > api/admin.openapi.yaml
npm --prefix web run contracts
```

Management uses cookie-only sessions and exact Origin + CSRF on mutations. The
public inference APIs retain their native OpenAI/Anthropic response contracts.
