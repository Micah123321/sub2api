# Performance candidate 2026-12-01

Status: published release candidate; deployment requested, but production activation is pending successful validation and an artifact-bound command plan.

## Source baseline

The application starts from the deployed 0.2.26-custom-selected-20261129 gateway and team-usage-20261129 panel sources. It preserves the production protocol fixes, dynamic platform catalog, native_compaction_v2 filters, separate Team/Business snapshot tables and existing scheduling semantics. The older local development tree was not used as a whole-application replacement. Existing dependency lockfiles and existing 303 SQL migrations remain unchanged.

## Changes

- User-scoped global image pagination, batch user quotas, cursor-based usage export and exact batched cost windows.
- Epoch-aware scheduler fallback, bounded empty snapshots, batch parent lookups, transactional membership events and processed_at-based outbox acknowledgements.
- Bounded panel list/cost caches, incremental job counters, paged details, coalesced SSE and cancellable worker handoff.
- Per-item encrypted v2 trial-scan persistence, retaining v1 reads.
- Lazy XLSX/admin pages, default 50-row detail paging, mutually exclusive mobile/desktop views, visibility-aware refresh and image-detail polling that does not overlap slow requests.
- Public transparency includes Plus, Team and Business: capacity-weighted usage and exhaustion prediction inputs, combined 48-hour snapshot history, and account-count-based reset/coverage statistics. Planning capacity weights do not replace observed dollar costs.

## Validation status

Completed on this candidate: full Go build, Go vet with unit tags for repository/service/handlers, main frontend TypeScript and Vite production build, panel TypeScript checks and web/server production build. Integration review found and fixed an incomplete test file, a missing Go import, two image-detail polling regressions, delayed account-cache eviction, excessive platform invalidation, serial outbox metadata reads, business-pool lease starvation and duplicate parent reads. Focused regression cases were added. Dedicated lock connections add up to two transient database sessions per instance without consuming business-pool slots. CI Go version verification now reads go.mod.

The first published commit (faa5a280d) passed CI frontend typecheck/critical Vitest and release helpers. CI exposed 29 Go lint findings, outdated model/cache accounting test contracts, two scheduler fixture mismatches, an incomplete Apple container fixture, and a pre-existing Ultra sub-tier recognition gap. The follow-up patch addresses these without suppressing checks or changing production model order or cache accounting rules; a fresh CI result is required.

Pending: successful candidate Go behavioral suites, panel Vitest, main frontend locale completeness test, isolated PostgreSQL/Redis migration/concurrency validation and headless browser screenshots/interactions. The host currently has no reviewed isolation profile targeting this candidate directory. Earlier passing tests from the development workspace do not validate this production-baseline port. Builds alone do not prove functional compatibility.

## Deployment constraints

Two additive migrations introduce scheduler_outbox.processed_at and its partial pending index. Invalid concurrent index creation is cleaned up before retry. Validate the complete migration filename/checksum and index indisvalid/indisready state. Old and new outbox consumers must not overlap. Preserve the running Compose chain, mounts and credentials; take consistent database backups before activation.

The old panel cannot read new v2 scan records. An image-only rollback is insufficient after new writes; use a compatible recovery build or a separately validated conversion. Restoring an old database backup would lose subsequent writes and requires an explicit data-impact decision. Do not automatically restore databases.

Production activation remains blocked until the pending candidate validation and a precise artifact-bound rollout/rollback plan have been reviewed.
