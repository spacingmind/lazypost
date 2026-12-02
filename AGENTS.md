# AGENTS.md

Guidance for coding agents (and humans) working in this repo.

- Read `docs/SPEC.md` first; it is the source of truth for v0.1 scope and acceptance criteria.
- Go, standard library first. No CGO (`modernc.org/sqlite`). Keep dependencies few and well known; justify new ones in the PR.
- Layout: `cmd/lazypost` (main + CLI), `internal/...` (config, db + migrations, domain, scheduler, networks/x, networks/meta,
  api, mcp, web, webhooks, crypto, ssrf). Network clients are interfaces with fakes for tests.
- Every change ships with tests. `gofmt`, `go vet ./...`, `go test -race ./...` must pass before a PR.
- Never commit secrets, real tokens, `.env` files or SQLite databases. Use `.env.example` for documentation.
- Never call real X/Meta APIs in tests; use `httptest` fakes or `LAZYPOST_PUBLISH_DRY_RUN`.
- When you cancel a long test run, kill the whole process tree; don't leave orphaned `go test` processes behind.
- Branches: `feat/<topic>`, PRs target `main`, no stacked PRs. Conventional commit messages. Agents never merge.
