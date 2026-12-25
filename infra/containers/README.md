# OCI images

`Dockerfile.api` builds the API, worker, migration, and reconciliation
binaries in a pinned multi-stage build and runs them as the non-root
`distroless` user. The named `api` and `worker` targets provide unambiguous
entrypoints; migration, reconciliation, and simulator jobs may override the
entrypoint on the `api` target:

- `/app/kredit-api`
- `/app/kredit-worker`
- `/app/kredit-migrate`
- `/app/kredit-reconcile`
- `/app/kredit-provider-simulator` (development and contract tests only)

The image does not contain secrets and expects all production configuration
through the deployment environment. It must remain behind the application’s
durability/readiness gate until every domain aggregate is PostgreSQL-backed.

`Dockerfile.web` builds the SvelteKit application with the official Node
adapter, precompresses static assets, and runs as the non-root `node` user.
`BODY_SIZE_LIMIT` is 5M so a 2 MB document fits after base64 encoding. When the
image runs behind a reverse proxy, set `ADDRESS_HEADER` to the header in which
that proxy puts the verified visitor address (for example `X-Real-IP`; for
`X-Forwarded-For` also set `XFF_DEPTH`). Without it, all visitors are signed
with the proxy's address and share one API rate limit. Name only a header the
proxy overwrites.
The root Compose stack starts migrations, API, worker, and web in dependency
order alongside PostgreSQL, object storage, and the local mail sink.

The local PostgreSQL 18 service mounts its named volume at `/var/lib/postgresql`, matching the official image's versioned data directory. See [the official image documentation](https://hub.docker.com/_/postgres). An existing volume initialized by an older PostgreSQL major version requires a tested upgrade or dump/restore; changing the image tag or mount path does not upgrade database files. No existing volume is reset by the audit.
