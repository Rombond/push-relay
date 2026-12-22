# push-relay

Generic multi-app push relay (APNs + FCM), Go, MIT. Companion of Tipsarr (`~/Documents/Dev/arrStack/tipsarr`). Plan and decisions live in the Obsidian vault: `Serveur/Dev/Tipsarr/plans/Tipsarr - Push Relay Plan.md`.

- Checks: `gofmt -l .`, `go vet ./...`, `go test -race ./...` (CI runs the same plus a Docker build).
- Never log or store device tokens or raw keys. Alert text comes from templates; the request's `title`/`body` replace it only for apps with `free_text: true`. Never log them.
- v0.3.0 fields (`level`, `sound`, `thread`, `collapse`, `ttl`) are `free_text` only; `image` needs the app's `image_domains` (or its own `POST /v1/media` upload). Absent fields must keep the v0.2.0 payload byte for byte: `regression_test.go` in `internal/apns` and `internal/fcm`.
- `"enrich": true` (alerts the app completes from its own server): APNs `mutable-content`, FCM data-only with the template text in `data`. No caller text, so public keys may use it. Absent, the alert payload stays byte for byte the same.
- v0.4.0 open registration: public keys (`POST /v1/register`) never get free_text (`freeText()` in server.go). Schema changes go in `store.migrations` (PRAGMA user_version), never edit `schema`.
- `relay check` validates a config before a restart.
- New event: add it to `internal/templates/<app>.yaml` (en required) and to the README list.
- Never deploy or add a reverse proxy route without the user's explicit go.
- v1.1.0 live updates (`event: "live"`): enum and numbers only, no text or presentation field (`validateLive`), own daily quota (`LiveToday`/`RecordLive`).
- Background pushes (`"background": true`, apps with `background: true`): no text or presentation field, the event must be a template, same quota as alerts. Absent, the alert payload stays byte for byte the same.

## Branches and release (same as Tipsarr)
- `master` is protected (PR only, owner bypass), `develop` is the integration branch (never deleted). Feature branches → PR to `develop`; `develop` → PR to `master`; tag `vX.Y.Z` on master.
- CI (`ci.yml`) on pushes to master/develop and every PR. Preview images (`preview.yml`, amd64 + arm64): `ghcr.io/rombond/push-relay:develop` and `:pr-<n>` (deleted when the PR closes). Release (`release.yml`) on tags: `:X.Y.Z`, `:X.Y`, `:latest`, multi-arch, SBOM + provenance, keyless cosign signature. Weekly `ghcr-cleanup.yml` drops untagged versions.
- Actions pinned by commit SHA and base images by digest; Dependabot moves them monthly.
- Never push to master, tag or deploy without the user's explicit go.
