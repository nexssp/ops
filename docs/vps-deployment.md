# Shared VPS deployment

OPS provides a reusable `vps` adapter for projects that opt into its manifest-driven release workflow. `nexss.ops.yml` declares build, runtime, health, environment, backup, and hook behavior. Remote driver commands target Linux VPSes with `sh`, GNU core utilities, and `base64 -d`; systemd runtimes require the corresponding systemd service manager. Concrete target values live in a private profile outside the repository; manifest templates and safe defaults populate predictable paths automatically, while values such as the SSH host and public health origin still need project-specific input when they are not declared. Secrets live in the platform-native secret store.

The driver assumes the VPS is already provisioned. It does not install PostgreSQL, Redis, nginx, PHP-FPM, systemd units, or OpenObserve. The SSH account needs write access to the declared release and backup locations and strict host-key trust. System-level services require non-interactive permission to restart only the declared unit; user-level services run as the SSH account through its existing systemd user manager.

## Create a project-specific scaffold

From a project directory, run:

```sh
nexssops vps:init
```

The command creates `nexss.ops.yml` when absent or merges missing VPS settings into an existing file. It fills only absent or blank fields, preserving existing non-blank values, setup settings, comments, and unrelated YAML nodes. It derives `project.name` from the directory only when missing, sets `ops.adapter: vps` only when missing, and supplies `ops.deployment.root_template: /home/{username}/apps/{project}` only when no value exists. It prompts only for missing project-specific values; build steps are optional and are prompted only if the manifest has no `build` field. A complete VPS configuration is left unchanged. Existing conflicting adapters or deployment drivers, malformed YAML, and invalid known settings stop the command without writing. OPS still enforces its strict schema when loading the result, so preserved unsupported fields may need correction. The scaffold remains separate from `ui:init`.

This is configuration generation only: it leaves `_nexss.yml` untouched, does not contact or provision a VPS, install software or services, collect SSH details, or deploy. SSH routing and service-specific paths are collected later by `nexssops target` into a private profile outside the repository. Review the generated manifest, add any project-specific environment and backup configuration, and validate the deployment plan before deploying.

## Guided commands

From a project directory containing `nexss.ops.yml`:

```sh
nexssops project
```

The menu offers private target setup, local development setup/start, project settings, deploy, backup, code rollback, and—when an external systemd environment is configured—environment-only update and undo. Direct commands are:

```sh
nexssops target
nexssops dev setup
nexssops dev
nexssops setup
nexssops deploy
nexssops backup
nexssops rollback
nexssops env update
nexssops env undo
```

Target setup stores operator-specific configuration under the OS user config directory at `nexss/ops/targets.yml`; `NEXSS_OPS_TARGETS_FILE` can select another private file. The profile is written atomically with mode `0600`. On Unix, OPS rejects group/world-readable profile files and symlinks. Do not commit real target values.

`nexssops setup` stores `secret: true` project settings in the platform-native secret store and ordinary settings in a separate readable JSON file under the OS user configuration directory. See [Settings storage](project-setup.md#settings-storage). A manifest may set `project.secret_namespace` when separate components intentionally share settings; otherwise project folders remain isolated. For VPS projects, both secret and ordinary app settings are additionally scoped by the selected target profile, so `production` and `staging` do not reuse each other's `DATABASE_URL` or other app configuration. Run setup with each profile selected to configure its values. Target-shared service credentials remain separately scoped to the target profile. Runtime bindings are written to the external environment file on deploy or `nexssops env update`.

## Target profile

Set up a profile once, then add a binding for each project. Keep SSH connection details and concrete remote paths out of `nexss.ops.yml` and tracked examples. Target setup applies safe path defaults automatically and writes the resolved values only to the private profile. The SSH host and account are collected once; the observed SSH port defaults to `22`. A declared health origin is also applied automatically; otherwise OPS asks for it and shows an example because it cannot safely guess a project's domain:

- SSH host, account, port, and optional identity/known-hosts file.
- Per-project release root, optional external `public_root`, existing systemd unit when needed, external environment-file path and permissions, health-check origin, and optional backup root. Missing release roots use `/home/{username}/apps/{project}`; runtime environment files use `/home/{username}/apps/{project}/shared/.env` with mode `0600`. Public roots are applied from `public_root_template` when declared; otherwise setup asks for the actual configured site document root and shows an example because hosting layouts vary. OPS rejects bindings on the same SSH endpoint that reuse a systemd service or overlap managed release, public, backup, environment, or OPS-generated environment-sibling paths.
- Shared Redis host/port/TLS/database and the administrator username used only to provision project ACLs.
- Optional shared OpenObserve OTLP endpoint and target-secret reference for its authorization header.

Enter the observed Redis port during target setup; OPS does not probe or guess service ports. Strict SSH host-key checking is always enabled. Add the expected host key to `known_hosts` before connecting. OPS explicitly uses the configured `known_hosts_file`, or `~/.ssh/known_hosts` when it is omitted, and does not trust global host-key files. Release upload and activation require that file to be present, readable, non-empty, and unchanged between phases; its path and SHA-256 state are bound to the release plan.
Each SSH invocation also has a hard 30-minute process deadline; a shorter caller deadline or cancellation takes precedence. The 15-second connection timeout and server-alive probes cover connection/liveness checks but do not replace this overall command deadline.

## Manifest behavior

`ops.adapter` is `vps`, and `ops.deployment` uses schema version `1`. The manifest can declare:

- An artifact directory, optional project-relative exclusions, and an `executable_files` list for files that must retain mode `0755` when packaging on platforms such as Windows. Local build commands are argument arrays (no shell interpretation). Artifacts reject symlinks and special files and are size/count limited.
- Optional `root_template`, `public_root_template`, and `environment_file_template` values for target setup. `{username}` expands to the configured SSH account and `{project}` to `project.name`. When omitted, OPS uses the standard release and environment-file patterns; it does not guess a public document root. Declared patterns and standard defaults are applied automatically to new target bindings. Existing saved paths are never silently replaced.
- `runtime.kind: systemd` for an existing service, or `runtime.kind: static` when a preconfigured web server serves the `current` release pointer without a shared-service restart. For systemd, set `runtime.service_name` to the existing unit; otherwise target setup defaults to `<project>.service`. OPS saves the resolved unit in that project's private target binding, so later runs reuse it. Static deployments do not restart a service during activation, rollback, or environment-only update/undo. Systemd uses the existing system-level default; set `runtime.systemd_scope: user` to operate the SSH account's existing `systemctl --user` manager without `sudo`.
- `runtime.public_directory` to expose a project-relative directory through the target profile's private `public_root`. OPS atomically switches that external document-root path to `current/<public_directory>` during activation and selected-release rollback. When the existing public path is a real directory, the first switch preserves it at `<public_root>.nexss-ops-backup`; an existing backup, unsafe path, or redirection stops the operation without replacing the destination.
- An optional `runtime.environment_file_link` to link a private external environment file into a release.
- Runtime environment bindings from provider catalog fields and declared setup settings, plus non-secret fixed defaults. Catalog-owned standard fields selected in `ops.setup.catalog` are added as same-name bindings automatically for deployed projects; do not repeat them in `deployment.environment`. Set `environment_from_catalog: false` when the application manages provider settings itself, so setup fields do not force an OPS-managed runtime environment file. OpenObserve auth stays in the target secret store and is emitted only as OTLP exporter headers, never as a raw runtime setting. For app-specific setup fields, set `environment_from_settings: true` to infer same-name bindings, and use `environment_exclude` for setup-only values. Use explicit `environment` entries only when the application's variable name differs from the setting ID. Inferred app settings can include secrets, so review which application variables the app should receive. Runtime files default to mode `0600`; mode `0640` requires an explicitly configured Unix group.
- An explicit liveness or readiness endpoint and timeout. `health.path` is an absolute URL path only; query strings and fragments are not supported. Set `health.base_url` when the public origin is known; target setup then stores it automatically with the private target binding. Without it, setup asks for the origin and shows `https://your-site.example` as an example. Liveness only proves that the process responds; it does not prove dependency readiness. Probes run on the controller by default; set `health.run_from: target` to run the HTTP probe on the VPS, for private loopback endpoints.
- Pre-activation hooks, and either the built-in `postgres_backup` action or a project-owned backup hook. Hook failures include bounded captured output with configured values redacted, identify the runtime-variable names available to the hook, and point to setup for the selected target profile.
- Optional Redis ACL and best-effort OpenObserve configuration.

The selected artifact directory's contents unpack into each immutable release. A private local plan record binds the archive digest and normalized manifest at build, then the selected profile, SSH endpoint/user/port/key reference, effective known-hosts file state, and project target binding at upload. Activation revalidates the current manifest and target before any SSH side effect, and requires the remote archive digest to match the locally verified artifact; an existing release directory is reused only when its OPS digest marker matches. Keep the private local release cache through activation; a remote release without its matching local plan cannot be activated. Missing or changed plan/target state fails closed, so changes to the manifest, profile, or known-hosts file require a new build and upload. The plan stores fingerprints rather than secret values; runtime secrets are fetched fresh at activation. OPS runs a configured backup before deployment, runs pre-activation hooks, switches `current`, switches the configured external public root, restarts systemd when applicable, and checks the declared HTTP endpoint. If activation or health fails, it restores the prior code pointer, public-root destination, and runtime environment. The `previous` pointer is updated after a healthy deployment. Each release also receives a protected runtime-environment revision; the first deploy with the updated OPS records the live environment on the currently active release before changing it. Code rollback restores the selected release's paired environment before restarting and health-checking it, and restores both code and environment if health fails. Environment-only updates and undo refresh the active release's revision. When deployment changes an existing external environment file, its protected one-step snapshot is retained as `<environment_file>.ops-previous` for `nexssops env undo`. Releases created before environment revisions were introduced have no pairing; OPS rejects rolling back to one when an external environment file is configured.

Runtime environment content is streamed over the strict-host-key SSH connection, not copied with plaintext SCP. On the target, OPS applies a private `umask 077`, creates an incoming file in the destination directory, applies the configured mode, retains the prior file, and atomically renames the new file into place; temporary files are removed on failure. The default VPS fallback is a normal owner-only environment file with mode `0600`: it is permission-protected, not encrypted at rest. Use only a private path writable by the service account, keep it outside the repository and web root, and do not enable group-readable mode unless the application's runtime group specifically requires it.

## GitHub Releases as an optional source

A project can opt into remote discovery and local fetch by declaring `ops.deployment.artifact.github_release`. The source identifies one `OWNER/REPO`, a setup setting with `secret: true` for `token_setting`, and a single archive filename pattern containing exactly one `{commit}` placeholder:

```yaml
artifact:
  path: dist/ops-artifact
  github_release:
    repository: OWNER/REPO
    token_setting: GITHUB_RELEASE_TOKEN
    archive_asset_pattern: app-{commit}.tar.gz
```

The referenced setting is read only from the platform-native secret store. OPS rejects binding it to build or runtime environments; do not expose it through project action providers. Remote listings are separate from the VPS's installed-release inventory. The source supports published GitHub Releases with one unambiguous commit-addressed archive plus its `<archive>.sha256` sidecar. Before download, OPS resolves the Git tag (including annotated tags) through GitHub's Git database and requires it to point to the commit named by the asset. The sidecar must name the expected archive and contain a matching 64-character SHA-256 digest. After extraction, the embedded `release-id` must match the tag commit and every packaged file must match `SHA256SUMS`. GitHub Actions workflow artifacts are a different source type and are not listed or fetched by this capability.

Archive path normalization is limited to one harmless `./` prefix and a trailing slash on directory entries; regular-file paths are not given the directory-slash exception. Normalized names are checked for duplicates. Absolute paths, parent traversal, repeated dot segments, backslashes, control characters, duplicate normalized paths, unsupported entry types, missing or malformed checksum data, and checksum mismatches are rejected before packaging.

The project menu offers distinct remote-list and fetch actions. Fetch requires interactive selection and confirmation, stages and verifies the archive in a private temporary directory, and saves the packaged result plus source provenance in the private local OPS cache. It leaves the project artifact directory untouched and refuses to overwrite an existing commit-addressed cache entry. Provenance records the repository, tag, asset name, commit, source SHA-256, and fetch time, but no credential. Fetch is local-only: it does not upload or activate the release; use the separate deployment workflow when ready.

## Environment-only updates

For a systemd project with an external runtime environment file, use:

```sh
nexssops env update
```

After readiness and explicit confirmation, OPS writes the current configured runtime values to that file, restarts the existing service, and checks health. It does not build, upload, create a release, or switch code. The previous environment file becomes a protected one-step undo point at `<environment_file>.ops-previous`. Restore it with:

```sh
nexssops env undo
```

Undo also restarts and health-checks the runtime; a successful undo consumes the undo point and updates the active code release's saved environment revision. If an update fails health verification, OPS restores the previous file and checks the restored runtime. Static-site build settings are different: changing them requires a new build and release, not a runtime environment update.

## Backups and recovery

A manifest may opt into the built-in verified PostgreSQL snapshot with `ops.deployment.postgres_backup`, naming the database environment variable and optionally the expected server major version. The target profile must provide a private `backup_root` that does not overlap the `releases`, `current`, or `previous` paths; it may be a sibling directory under the app root, such as `backups/postgres`. The driver checks the server/client version compatibility, creates a custom-format `pg_dump`, verifies it with `pg_restore --list`, writes a checksum and metadata, and publishes the snapshot only after verification. It runs this backup before deployment and code rollback, and `nexssops backup` runs it on demand.

Alternatively, a project can declare a backup hook for data or provider-specific behavior. Hooks are argument arrays run in the selected release; OPS does not infer a restore procedure. Configure and verify a project hook against the real database and destination. Backups are not automatically offsite unless the project explicitly makes the destination offsite and verifies it.

`nexssops rollback` lists inactive installed retained releases, marks the previous release, and asks the operator to select and confirm the target. OPS restores that release's saved runtime environment, switches code, restarts the selected runtime, and checks health; failed health verification restores the former code and environment. It does not restore a database or application data. A red readiness check does not itself block a separately confirmed backup or code rollback, but the adapter still validates the target when the action runs. Database restore is a separate, deliberate, project-specific operation.

`nexssops upload` without a release ID offers verified local builds in newest-first numbered order and shows whether each is already installed or staged on the target. Target inventory is read-only; the selected upload still requires confirmation. `nexssops releases cleanup` previews exact inactive release directories and, after confirmation, rechecks the active and previous pointers plus the three newest releases on the target before deleting anything. The active/previous releases and at least the three newest releases are never cleanup candidates.

OpenObserve is optional and is not installed by OPS. When configured, OPS supplies endpoint, auth header, service name, and a short exporter timeout. Application initialization and export must themselves be bounded and best-effort so telemetry cannot block startup or availability.

The VPS adapter writes both the standard `OTEL_EXPORTER_OTLP_*` variables and the Nexss observability variables `OTLP_ENDPOINT`, `OTLP_HEADERS`, and `OTLP_INSECURE`. The latter uses the target profile's shared endpoint and authorization secret; HTTP endpoints set `OTLP_INSECURE=true`, while HTTPS endpoints set it to `false`.

## NFlow VPS example: scaffold only

`examples/vps/nflow/nexss.ops.yml` and `examples/vps/nflow/ui/nexss.ops.yml` are scaffolds, not deployable or production-ready NFlow configuration, and are separate from the current `nflow_backend` project. Its Taskfile provides local UI checks/build, NFlow checks, migrations, and commands to start the HTTP and NATS services; those commands are not themselves a production release or serving path.

Before treating this scaffold as deployable, add and validate a project-specific API release/build path, an explicit UI build and static-serving/reverse-proxy path, a dependency-aware readiness check, and a verified project backup hook. `/health/live` is a liveness endpoint, not a readiness check. The example's `postgres_backup` declaration and sample target profile do not establish that a project backup has been run or verified. Do not deploy these scaffold manifests to production.

The scaffold records the Turnstile contract for later implementation: API `AUTH_TURNSTILE_ENABLED` defaults to `true`; the UI maps that shared toggle to `PUBLIC_TURNSTILE_ENABLED` (true/on by default); `PUBLIC_TURNSTILE_SITE_KEY` is required only while enabled. The API's `AUTH_TURNSTILE_SECRET_KEY` and `AUTH_TURNSTILE_HOSTNAME` are also conditional on enablement. API/UI release separation, Bun build commands, migration hooks, Redis ACL settings, and `/health/live` in these examples are illustrative pending project-specific validation. Before any future deployment, verify Redis TLS on the real target and apply the separate Auth change as well.

## KSeF and Boost deployment boundaries

Projects that declare `ops.adapter: vps` use the shared manifest-driven lifecycle described above. An optional `ops.menu_actions` provider adds project-owned operations to that menu without changing shared defaults; OPS validates the provider ID, resolves a fixed executable, bounds its JSON protocol, and requires confirmation for declared mutations. `ops.native_menu` remains a full replacement for projects that intentionally own the entire workflow and cannot be combined with `ops.menu_actions`. Generic lifecycle commands never act as aliases for an arbitrary native menu.

## Example target profile shape

These fake `.invalid` values show the file shape only. Replace them in the private target profile; never commit the file:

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
      nflow-backend-api:
        root: /srv/apps/nflow-backend-api
        backup_root: /srv/backups/nflow-backend-api
        service: nflow-backend-api.service
        environment_file: /etc/ops/nflow-backend-api.env
        health_base_url: https://auth.example.invalid
      nflow-backend-ui:
        root: /srv/apps/nflow-backend-ui
        health_base_url: https://auth.example.invalid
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

Hostnames, actual ports, usernames, paths, service units, and secret references belong only in the private profile and native secret store. Before using a group-readable environment file, confirm that the group is the specific application runtime group and that the deploy account can apply it.
