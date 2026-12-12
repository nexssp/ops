# Shared VPS deployment

OPS includes one built-in `vps` adapter for Go, PHP, and NFlow projects. Each project keeps only portable build, runtime, health, Redis ACL, and hook declarations in `_nexss.yml`. SSH routing, remote directories, service unit names, health origins, Redis endpoints, and external environment-file paths live in a private target profile outside the repository. Credentials are stored in the operating system keyring.

The driver assumes the VPS is already provisioned. It does not install PostgreSQL, Redis, nginx, PHP-FPM, project systemd units, or OpenObserve. Existing shared services are referenced by the profile; OPS only creates a distinct Redis ACL user for each project. The deploy account needs write access to its release root and environment file, strict SSH host-key trust, and non-interactive permission to restart only the declared systemd unit when the project uses the `systemd` runtime.

## Guided commands

From a project directory containing `_nexss.yml`:

```sh
nexssp project
```

The menu offers private target setup, project secret setup, deploy, backup, and code-only rollback. The corresponding direct commands are `nexssp target`, `nexssp setup`, `nexssp deploy`, `nexssp backup`, and `nexssp rollback`. Target setup is interactive and saves to the OS user config directory under `nexss/ops/targets.yml`; `NEXSS_OPS_TARGETS_FILE` can select a different private file. The profile directory is created privately and the file is written atomically with mode `0600`. On Unix, OPS refuses group/world-readable profile files and symlinks.

Set up each target profile once, then add a per-project binding. Do not copy real target values into `_nexss.yml` or examples. Target profile settings include:

- SSH host, account, port, optional identity/known-hosts file.
- Per-project release root, existing systemd unit (when needed), external environment-file path and permissions, and health-check origin.
- Shared Redis host/port/TLS/database and the administrator username used only to provision project ACLs.
- Optional shared OpenObserve OTLP endpoint and a profile-keyring reference for its auth header.

The port inventory may be different from defaults; enter the actual observed Redis port during target setup. The driver does not probe or guess service ports. Strict SSH host-key checking is always enabled; add the expected host key to `known_hosts` before connecting.

## Manifest fields

`ops.adapter` must be `vps`, and `ops.deployment` uses schema version `1`. The manifest declares:

- An artifact directory and optional exact project-relative exclusions. OPS packages regular files only, rejects symlinks and special files, and caps archives at 256 MiB and 100,000 entries.
- Build commands as argument arrays, run locally in order without a shell. A command can use `dir` to run under a project-relative directory. Build output is suppressed; failures report a generic error.
- `runtime.kind: systemd` for an existing service OPS should restart after activation, or `runtime.kind: static` when a preconfigured web server serves the `current` release pointer without restarting a shared service.
- Optional `runtime.environment_file_link` for an application that reads a dotenv-style file from its release directory. OPS creates that link to the external profile path after unpacking the release; the link path itself is portable and must stay inside the release.
- Environment bindings from declared setup settings. Secret values are read from the native keyring and written only to the external environment file. Default file mode is `0600`. Mode `0640` is permitted only with a specifically configured Unix group for a runtime that must read the file directly.
- An explicit health-check `kind` (`readiness` or `liveness`), path, and timeout. A liveness endpoint proves only that the process responds; it is not a dependency/readiness check.
- A required, project-specific backup hook and optional `before_activate` hooks. Hooks are argument arrays, not shell strings; if invoking a script, declare the script path as an argument.

The selected artifact directory's contents (not its containing directory name) unpack directly into each immutable release root. The VPS driver runs pre-activation hooks, atomically switches the `current` symlink, restarts the configured service if applicable, then polls the configured HTTP endpoint. A failed restart or health check switches the code pointer back and restores the prior external environment file. The previous release pointer is updated after a healthy deployment.

## Existing shared services and per-project Redis

PostgreSQL and other databases are never provisioned by this workflow. Put each project's existing database connection string in its required secret setup setting; it is stored in that project's keyring namespace and mapped to its runtime environment.

Redis uses the configured shared service, but each project gets a generated password and its own ACL username. The Redis administrator password is stored in the target-profile keyring, not in the project repository. The generated application password is stored in that project's keyring. A manifest must declare one restricted key pattern and an explicit positive command allowlist; wildcards, command categories, ACL/admin commands, and broad key patterns are rejected. Review the allowlist against the application's actual Redis calls before provisioning.

## Go, PHP, and NFlow behavior

The generic examples under `examples/vps/` show the intended shape; they are non-production templates and their build paths, hooks, Redis commands, and health endpoints must match each app.

For Go, build a self-contained binary under the declared artifact directory (the example puts it at `current/app`) and bind it to an already-installed systemd unit. For PHP, the example stages a release directory, links the private external environment file as `.env`, and uses `runtime.kind: static` so a shared PHP-FPM service is not restarted for every app deploy. Configure existing nginx to serve the profile's `current/public` path and configure the appropriate PHP-FPM pool to read the external file. If the app requires an FPM reload, use a dedicated per-project unit or explicitly accept the impact of restarting the selected shared unit; OPS does not rewrite nginx or PHP-FPM configuration.

For NFlow, place `nflow run migrate.nflow` in `hooks.before_activate`. It runs in the new release before code activation. The HTTP service starts only after the `current` pointer switches. The NFlow example labels `/health/live` as `liveness`; it must not be treated as dependency readiness. Use a separate readiness endpoint when the app provides one.

## Backups, rollback, and observability

`nexssp backup` runs only the project's declared backup hook from the current release. OPS does not infer database semantics, claim offsite backups, or perform database restore. Configure and verify each project hook against its real database and backup destination.

`nexssp rollback` switches code to the previous release, restarts the selected runtime, and verifies its HTTP endpoint. It leaves database contents and the current external runtime settings unchanged; keep settings backward-compatible with the previous code. Database restore is a separate project-specific operation.

OpenObserve is optional and is not installed by OPS. Install/configure it as an explicit infrastructure step, then store its OTLP endpoint in the private target profile and its auth header in the target-profile keyring. OPS supplies endpoint, header, service name, and a short exporter timeout as environment settings only when configured. Application exporter initialization and export must themselves be best-effort and bounded so telemetry cannot block startup or API availability; the OPS manifest cannot enforce application-library behavior.

## Example target profile shape

These fake `.invalid` values illustrate the file shape only. Replace them in the private target profile; do not commit the file:

```yaml
version: 1
profiles:
  production:
    ssh:
      host: vps.example.invalid
      user: deploy
      port: 22
      known_hosts_file: /home/operator/.ssh/known_hosts
    projects:
      go-app-example:
        root: /srv/apps/go-app-example
        service: go-app-example.service
        environment_file: /etc/ops/go-app-example.env
        health_base_url: https://go-app.example.invalid
      php-app-example:
        root: /srv/apps/php-app-example
        environment_file: /etc/ops/php-app-example.env
        environment_file_mode: "0640"
        environment_file_group: www-data
        health_base_url: https://php-app.example.invalid
      nflow-backend-demo:
        root: /srv/apps/nflow-backend-demo
        service: nflow-backend-demo.service
        environment_file: /etc/ops/nflow-backend-demo.env
        health_base_url: https://nflow-app.example.invalid
    redis:
      host: redis.example.invalid
      port: 6380 # illustrative only; enter the observed port
      admin_user: ops-provisioner
      tls: true
      database: 0
    openobserve:
      endpoint: https://observe.example.invalid/api/default
      auth_secret_ref: OTEL_AUTH
```

The actual port, usernames, paths, service units, hostnames, and auth references belong only in the user's private profile and keyring. Before using a PHP group-readable environment file, confirm that the selected group is the specific application runtime group and that the profile's remote deploy account can apply it.
