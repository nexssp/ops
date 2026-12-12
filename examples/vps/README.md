# VPS deployment examples (non-production)

These `_nexss.yml` files demonstrate one shared `ops.adapter: vps` workflow for Go, PHP, and an NFlow-only backend. Names and routes are generic. They contain no target hostname, SSH account, deployment path, service unit, port inventory, or credentials.

Copy the relevant manifest into its project and adapt the build paths, packaged files, backup hook, health endpoint, environment variables, Redis command allowlist, and service behavior to that application's actual source and runtime. The example `./ops/backup.sh` command is a placeholder for a project-owned, verified backup hook; OPS does not create it or infer database backup/restore behavior. Do not copy a real target profile into the repository.

The PHP example stages source into `release`, excludes `.env` files, runs Composer there, and asks the target profile to link its private external environment file as `.env`. It uses `runtime.kind: static` so each PHP app deploy does not restart a shared PHP-FPM service. Configure existing nginx to serve the target profile's `current/public` path and configure the selected PHP-FPM pool/runtime group to read the external environment file. Use `environment_file_mode: "0640"` plus the specific runtime group only where direct file reads require it.

The NFlow example runs `nflow run migrate.nflow` from the new release before activation. Its `/health/live` check is deliberately labeled `liveness`, not dependency readiness. If the application later exposes a dependency-aware readiness endpoint, use that endpoint and label it `readiness`.

All examples treat PostgreSQL, Redis, nginx, PHP-FPM, and systemd units as infrastructure that already exists. The private target profile references the actual shared services; OPS does not install duplicates. Redis gets a separate generated application ACL credential per project, scoped to that project's key prefix and explicit command list.
