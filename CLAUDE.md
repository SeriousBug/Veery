# Veery

Self-hosted web app to manage Docker containers, with passkey-first login (optional OIDC SSO). Ships as a single
static Go binary with the web UI embedded (distroless/static base).

## Stack

- **Backend:** Go (module `github.com/SeriousBug/Veery`, `internal/` packages). HTTP via the
  stdlib `net/http` mux with method+path patterns (e.g. `"DELETE /api/users/{id}"`).
- **Frontend:** TypeScript + React 19 SPA in `web/`. TanStack Router + TanStack Query, Ark UI
  components, Panda CSS for styling, `lucide-react` icons, Vite build. Package manager is `pnpm`.
- **Auth:** WebAuthn passkeys, no passwords, plus optional OIDC single sign-on. Session cookie.
  First run prints a one-time admin enrollment link to the logs; admins mint single-use invite
  links from the UI. OIDC is additive and off unless `VEERY_OIDC_ISSUER`/`VEERY_OIDC_CLIENT_ID`
  are set; see `docs/oidc.md`.

## Layout

- `cmd/veery/`: main entrypoint. `veery invite [--normal]` mints a recovery enrollment link from
  the host (full-lockout escape hatch). `veery apply-update --container X --job Y` is what the
  self-update helper container runs; it is not meant to be invoked by hand.
- `internal/api/`: shared request/response types (`types.go`). **Source of truth for TS types.**
- `internal/server/`: HTTP handlers, routing (`server.go`), auth middleware (`middleware.go`,
  `requireAuth`/`requireAdmin`), auth handlers (`auth_handlers.go`).
  `status_handlers.go` serves `GET /api/status`, a read-only report opened by its own key, see
  `docs/status.md`.
- `internal/auth/`: WebAuthn, invites, sessions, users.
- `internal/oidc/`: OIDC relying party. Provider-agnostic (pocket-id, Keycloak, ...); discovers the
  provider, runs the authorization-code + PKCE flow, verifies the ID token, and returns the claims
  the server maps to a user. `internal/oidc/fakeidp/` is the in-process test provider. Server
  handlers (`oidc_handlers.go`) find or provision the user and sync admin from groups; see
  `docs/oidc.md`.
- `internal/store/`: SQLite persistence (`accessors.go`, `oidc.go` for `oidc_identities`).
- `internal/docker/`, `internal/metrics/`: container management and host/container metrics.
  Updates are transactional and Veery updates itself via a helper container, see `docs/updates.md`.
  Containers are the user's to create and edit (Veery only adopts them), so `reconcile.go` picks up
  what they change behind Veery's back, see `docs/reconcile.md`. Optional mdadm (Linux software
  RAID) health reads `${HOST_PROC}/mdstat` + `${HOST_SYS}/block/*/md/` (`mdadm.go`, no `mdadm`
  binary); enable by mounting host `/proc` and `/sys` and setting `HOST_PROC`/`HOST_SYS` (same
  mounts host metrics need); starting a scan needs `/sys` mounted **writable**, running as root,
  and `CAP_SYS_ADMIN`. Failed starts surface as `MdArray.ScanFailure` and `raid_scan_failed`, see
  `docs/mdadm.md`.
- `internal/raidwatch/`: stateful mdadm poller on top of `ScanMdadm`: edge-triggered RAID alerts
  (`raid_scan_started`/`raid_scan_finished`/`raid_unhealthy`/`raid_disk_offline`), the Veery-tracked
  last-scan time (`MdArray.LastScanAt`), and per-array scheduled scrubs from iCal RRULE strings
  (rrule-go), evaluated in the server's `TZ`, see `docs/mdadm.md`.
- `internal/notify/`: notifications via Shoutrrr service URLs (Discord, ntfy, Slack, webhooks, ...).
  Config comes from `VEERY_NOTIFY_URLS`/`VEERY_NOTIFY_EVENTS` or, unset, from the DB and the UI.
  Each target picks its own events (`api.NotificationTarget`); the env vars apply one event list to
  every target.
  Targets hold webhook tokens, so the routes are `requireAdmin` and URLs are redacted in logs.
  `Notify` also records every event to the `events` table (`store/events.go`) whether or not it is
  delivered, and broadcasts a `WSTypeEvent` to admin WS clients. The admin-only event log
  (`GET /api/events`, cursor-paginated, `web/src/routes/Events.tsx`) is that searchable history,
  see `docs/events.md`.
- `web/src/routes/`: page components. `web/src/api/http.ts`: fetch wrapper (`http.get/post/put/del`).
  `web/src/auth/AuthProvider.tsx`: `useAuth()` gives the current `user`.
- `web/embed.go`: embeds `web/dist` into the Go binary via `//go:embed`.

## Type generation

TS API types in `web/src/api/generated.ts` are generated from Go structs in `internal/api` via
**tygo** (`tygo.yaml`). After changing Go API types, regenerate rather than hand-editing the
`.ts` file.

## Build / check

```sh
go build ./...            # backend (needs web/dist to exist for the embed)
cd web && pnpm typecheck  # panda codegen + tsc --noEmit
cd web && pnpm build      # panda codegen + vite build -> web/dist (run before go build)
```

## Conventions

- Admin-only API routes are wrapped in `s.requireAdmin(...)` in `server.go`. Destructive user
  actions (delete user) guard against removing the last admin server-side.
- Frontend destructive actions go through `components/ConfirmDialog.tsx` (`tone="danger"`) and
  report outcomes via the toaster (`lib/toaster.ts`, `toaster.create({ type, title })`).
