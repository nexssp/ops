# Project setup and deployment

The OPS project contract gives projects one generic setup and deployment entry point while keeping app-specific behavior in adapters. A folder selects providers from the OPS-owned catalog and declares its app-specific settings in `nexss.ops.yml`; the adapter validates project-specific rules, stores credentials, reports readiness, and performs that project's deploy steps.

OPS reads only `nexss.ops.yml`. Keep Nexss Programmer configuration in `_nexss.yml`; OPS does not read that file. An OPS manifest contains only the `project` and `ops` top-level sections, and unknown fields are rejected instead of silently ignored.

## Add setup metadata to `nexss.ops.yml`

```yaml
project:
  name: sample-service
  # Optional: share native secret values with another manifest/component.
  secret_namespace: sample-auth

ops:
  version: 1
  adapter: sample-service
  setup:
    catalog:
      database:
        - provider: postgresql
          prefix: AUTH_
        - provider: postgresql
          prefix: PRODUCTS_
      cache:
        - provider: redis
          prefix: SESSIONS_
        - provider: redis
          prefix: RATE_LIMIT_
      login:
        - google
      payments:
        - stripe
      email:
        - resend
      security:
        - turnstile
      ai:
        - provider: openai-compatible
          prefix: PRIMARY_
        - provider: openai-compatible
          prefix: SECONDARY_
    defaults:
      AUTH_DB_MAX_CONNS: "50"
    settings:
      - id: BASE_URL
        label: Public service URL
        type: url
      - id: DATA_DIR
        label: Local data directory
        required: false
```

The `ops.version` value is required and currently must be `1`. Adapter-backed projects require a lowercase `ops.adapter` identifier. Provider definitions—including names, documentation links, categories, types, and standard environment-field schemas—live in the versioned OPS-owned [`project/providers.yml`](../project/providers.yml), embedded in the Go binary and used by both provider inspection commands and manifest loading. Select providers under `ops.setup.catalog.<category>` using a legacy scalar such as `postgresql`, or a mapping with `provider` and an optional `prefix`. A prefix is an environment-name prefix ending in `_`; OPS prepends it to every setting name owned by that selection, and the generated runtime binding uses the same prefixed name. For example, `AUTH_` on PostgreSQL creates `AUTH_DATABASE_URL`, `AUTH_DB_MAX_CONNS`, and the other `AUTH_...` fields; `RATE_LIMIT_` on Redis creates `RATE_LIMIT_REDIS_URL`. Prefixes also create stable provider IDs such as `postgresql_auth`, `postgresql_products`, `redis_sessions`, and `redis_rate_limit`, which own their generated settings. An unprefixed singleton keeps its existing provider and setting IDs; repeated legacy scalar selections retain their numbered OpenAI-compatible names such as `OPENAI_COMPATIBLE_1_BASE_URL` and `OPENAI_COMPATIBLE_2_BASE_URL`. Repeating the same provider prefix is rejected as a duplicate provider selection. Projects declare only app-specific settings, mappings, and defaults. `ops.setup.defaults` can override a non-secret catalog or app setting's default by ID without restating its field schema. `nexssops providers list` and `nexssops providers info <category>/<id>` inspect this same embedded catalog without requiring a project manifest. Provider and setting IDs must be unique, and catalog URLs must be absolute HTTP or HTTPS links without embedded credentials. A setting defaults to type `string` and `required: true`; set `required: false` only for optional values. Catalog entries and generated settings describe configuration only; login, payment, email, security, and AI behavior remains in the project. `project.secret_namespace` is optional; use the same explicit namespace in separate manifests only when they intentionally share settings. Without it, project folders remain isolated.

Reusable provider credentials and connection options belong to the selected provider definition—for example, SMTP transport options, a mail service's API key/domain/region host, and payment API or webhook credentials. Keep app-specific choices such as URL-derived OAuth callbacks, sender identity, feature flags, and business-specific policy in the project's own settings rather than the global provider catalog. A VPS project using `ops.deployment.redis_acl` receives its Redis connection environment from that deployment feature; the VPS examples therefore keep the Redis ACL administrator secret as a project setting and do not also select the standalone Redis URL field.

A setting `label` is optional; when omitted, OPS uses its `id` as the displayed label.

For a project that already has a safe interactive operations workflow, `ops.native_menu.run` can declare its executable and arguments as an array. This launcher-only mode omits both `ops.adapter` and `ops.deployment`; the shared CLI runs the command from the manifest directory and streams the terminal directly, without a shell or adapter-protocol lookup. Generic lifecycle commands are rejected with guidance to use `nexssops project`. The native workflow remains responsible for its own status, confirmations, credentials, deploy, backup, and rollback behavior.

```yaml
ops:
  version: 1
  native_menu:
    run: ["./project-menu"]
```

For a project that uses the shared lifecycle but needs a few project-owned
operations, use `ops.menu_actions` instead of replacing the menu:

```yaml
ops:
  version: 1
  adapter: vps
  menu_actions:
    provider: invoicerx
```

OPS groups provider actions under a `Project-specific actions` submenu by
default; set `submenu: false` to list them inline. `ops.menu_actions.provider`
is a lowercase ID independent of `ops.adapter`; OPS resolves it only to the
fixed executable `nexssp-project-actions-<provider>` on `PATH`. A manifest cannot
provide an executable path, shell command, or arguments. `ops.native_menu` is a
full replacement and cannot be combined with `ops.menu_actions`.

The provider receives one bounded JSON request on stdin and returns one bounded
JSON response on stdout. The version-1 request contains only the absolute project
directory, project/adapter/provider identifiers, operation, action ID and
validated parameters. For the built-in VPS adapter it may also receive the
selected profile's non-secret SSH routing and project paths. It never receives
the full manifest, stored setting values, private key contents, or project/target
secret-store values. The process receives a filtered environment containing
standard runtime/SSH-agent variables rather than arbitrary environment secrets.
Providers can return up to 128 validated actions, each with a stable ID, title,
optional description, and up to 32 typed parameters. A mutating action must
include a confirmation message; OPS displays and requires that confirmation
before dispatch. Providers should return stable error codes, not sensitive error
text. This interface is for project-owned actions, not a substitute for OPS's
shared lifecycle or provider catalog.

Supported field types are `string`, `url`, `email`, `integer`, and `boolean`. Settings may declare a display-only `format` and a regular-expression `pattern`; OPS validates the pattern on entry and does not include entered values in validation errors. The manifest contains metadata only, never setting values. A `secret: true` setting is entered without terminal echo and stored in the host's native credential facility. Other settings are stored in a separate, human-readable JSON file under the user's OPS configuration directory. A non-secret `default` can supply a validated initial value. A secret string may opt into on-demand generation with `generate: {encoding: hex, bytes: 32}`; setup offers an explicit “Generate and display once” action, uses the operating system's cryptographic random source, and asks the user to confirm saving the displayed value to secure notes before staging it. For example, `bytes: 32` produces 32 random bytes encoded as 64 lowercase hexadecimal characters. Only declare a generator for secrets that should be replaceable; generated values are stored in the same native credential facility as manually entered secrets. `required_when` can make an otherwise optional setting required when a declared non-secret boolean setting has a specified value. Optional settings support three distinct actions: keep the current value, set a new value, or explicitly clear it. `0` consistently means back or exit. Catalog entries and their generated settings are configuration metadata: the project's adapter must implement any actual login, payment, email, security, or AI runtime integration.

VPS projects can use `default_template` for a target-relative default on a non-secret string setting. For example, `default_template: "{remote_base_path}/shared/data"` resolves `{remote_base_path}` from the selected project's actual release root in its private target profile. This keeps the manifest independent of a specific SSH username and follows a customized target root. An explicitly stored setting value takes precedence; otherwise OPS resolves the template for readiness and runtime environment generation. The placeholder must be the path prefix, and its suffix must be a normalized relative path. Target-relative defaults cannot be used for local build-environment bindings.

## Commands

See [VPS command workflows](vps-deployment.md) for setup, direct and phased deployment, rollback, runtime environment, backup, and release-maintenance commands.

To avoid repeating `--project`, place a selector in a workspace folder beside the project folder:

```yaml
# nexss.ops.config.yml
project_dir: ./nexss_invoicerx
```

The selected project still keeps its normal `nexss.ops.yml` inside `nexss_invoicerx`. With no `--project`, OPS uses `nexss.ops.yml` in the current folder when present; otherwise it reads `nexss.ops.config.yml` and resolves `project_dir` relative to that folder. An explicit `--project` always wins, and OPS does not search parent folders or fall back to `_nexss.yml`. `setup` shows provider links and readiness, validates proposed values, and calls the adapter only after the user reviews and confirms. Exiting or cancelling before confirmation leaves project and secret storage unchanged. Values are never displayed in the review summary. `nexssops project` runs the shared lifecycle menu, adding `ops.menu_actions` as a project-actions submenu or inline entries when declared. A launcher-only `ops.native_menu` replaces that menu; individual generic lifecycle commands are not mapped to native actions.

Run `nexssops vps:init` in a project folder to create or extend its VPS manifest; it does not provision or deploy a VPS. See [VPS command workflows](vps-deployment.md).

`deploy` checks readiness first and does not call the deploy operation while any required check is missing, invalid, or warning. A deploy call is always an explicit `nexssops deploy` action. For a VPS project with an external runtime environment, `nexssops env review` reads the bounded remote file over strict-host SSH and displays only declared runtime settings; secret values and undeclared variables are omitted. `nexssops env import` previews and, after confirmation, imports only present manifest-bound values into local OPS settings. Matching local values are replaced, while absent or undeclared settings and the VPS file are unchanged. Secret values are stored in native credential storage. Import is local-only: it does not change the remote environment; a later environment update or deploy remains a separate confirmed action and may trigger project-specific startup behavior. `nexssops env edit` opens the local declared-settings workflow; it does not edit the remote file. `nexssops env update` writes the configured runtime environment, restarts a systemd runtime or health-checks a static site without restarting, and never builds or switches code. `nexssops env undo` restores the one-step previous environment and uses the same systemd-versus-static behavior. Static build-time settings need a new release. These commands accept `--help`.

`nexssops env example` renders a runtime `.env` template to stdout from the selected project's `ops.deployment.environment` bindings and `environment_values` keys; redirect it to create or refresh `.env.example`. Add `--write` to create a new `.env` in the selected project directory; it refuses to overwrite an existing file and uses mode `0600` where Unix permissions apply. Bound non-secret setting defaults are included, secret settings are always blank, target-relative defaults stay blank with a note, and target-generated Redis connection values are blank. A catalog field may provide a non-secret `example` placeholder (for example the PostgreSQL `DATABASE_URL` shape). When the variable is blank and has no default or target-relative note, the example is emitted only as a comment above the blank assignment; it is never enabled as a value. `nexssops providers info <category>/<id>` displays the same placeholder. Direct `environment_values` entries are listed blank because their schema has no secret classification; build-only values are excluded. The manifest remains the source of truth, so regenerate the example after changing it. Credentials belong in `secret: true` setup settings. The command reads no stored settings or secrets and makes no adapter or network calls. Next-step guidance is written to stderr, keeping stdout redirection clean; for VPS projects it names `target`, `setup`, optional declared development commands, and `deploy`, while projects declaring `ops.native_menu` are directed to `nexssops project` instead of generic lifecycle commands. Keep `.env` out of version control.

An optional `ops.development` section declares local `setup` commands and one `start` command. Run them with `nexssops dev setup` and `nexssops dev`; they execute as argument arrays from within the project tree and do not contact a deployment target.

Backup and code rollback are separate confirmed recovery actions; OPS shows readiness status but does not block either action solely because a normal readiness check is red. A VPS manifest can use a verified built-in PostgreSQL custom-format snapshot or its own backup hook. Code rollback does not imply database restore. Each adapter remains responsible for validating its target and reporting action failures.

## Adapter executable

OPS includes a built-in shared VPS adapter for `ops.adapter: vps`. See [VPS command workflows](vps-deployment.md) for its supported command sequences. A project may compose optional project actions using `ops.menu_actions` without replacing those shared behaviors. For other adapter IDs such as `sample-service`, install an adapter executable named `nexssp-adapter-sample-service` on `PATH`. The CLI derives this fixed executable name from the validated adapter ID; it does not run a shell, accept a manifest-provided command path for an adapter, or auto-install custom adapters. A custom adapter is a separately installed program the user or project owner has chosen to make available.

The executable reads one bounded JSON request from stdin and writes one JSON response to stdout. It can implement the `project.Adapter` interface and call `project.ServeAdapter`; that helper validates the protocol, gates configure/deploy on readiness, and maps raw errors to stable error codes rather than serializing error text. Adapter stderr is suppressed by the shared CLI. A minimal entry point is:

```go
func main() {
    if err := project.ServeAdapter(
        context.Background(),
        sampleAdapter{},
        project.NativeSecretStoreFactory,
        os.Stdin,
        os.Stdout,
    ); err != nil {
        os.Exit(1)
    }
}
```

`Configure` receives explicit `set`, `keep`, and `clear` operations and the absolute project directory. It must validate all values before applying any changes, write ordinary configuration atomically where practical, and avoid partial secret writes. If an apply cannot be completed safely, roll back changes where possible and return a stable `project.AdapterError` code such as `apply_partial`; the CLI reports the code without echoing the values. A failure after partial writes cannot be made globally atomic across an arbitrary project filesystem and the host's native secret store, so each adapter must define its rollback behavior clearly.

`Readiness` is read-only and returns value-free checks. Each setting's check is marked required according to its declared requirement, including `required_when` conditions resolved from the current boolean setting or its default. A required check must be `ready` to allow setup to keep that value or to allow deployment. Adapters may add other checks such as database connectivity or migration state. Check IDs and status values are validated, and messages must not include secrets or provider response bodies.

## Settings storage

The default `SecretStore` boundary routes `secret: true` values to a platform-native backend: on Windows it protects values with DPAPI `CryptProtectData` at `CurrentUser` scope and persists only ciphertext in the current user's application configuration directory; on macOS and Linux/BSD it uses [go-keyring](https://github.com/zalando/go-keyring) with Keychain or Secret Service. Project and target-profile namespaces are separated, and the Windows backend has no plaintext-file fallback. On Unix-like systems, secret values are not written to files. Secret namespaces are keyed by adapter, project name, and absolute project directory, so two project folders do not share the same keys. Moving a project folder creates a different namespace.

Non-secret values are written atomically to a separate JSON file under the OS user's configuration directory; on Unix-like systems the file and directory are restricted to the user (`0600` file, `0700` directory). This file is readable, not encrypted, and stores only settings whose manifest does not mark them secret. If the manifest also declares secret settings, existing non-secret values from older OPS keyring storage migrate to the JSON store on first read. An ordinary-only project does not require or probe the native secret backend; any legacy values still stored there must be entered into the readable settings store. The Windows ordinary-settings file lives under the current user's application configuration directory and inherits that directory's Windows access controls.

Linux requires an active Secret Service implementation, commonly GNOME Keyring, when a project declares secret settings. Headless secret-bearing setups fail before prompting and ask the owner to make a Secret Service available or provide a separately reviewed backend. The shared CLI does not write secret values to `nexss.ops.yml`, shell profiles, or temporary files.

## Implementing an adapter

The Go API lives in package `github.com/nexssp/ops/project`. An adapter implements `ID`, `Configure`, `Readiness`, and `Deploy`; each method receives a `ProjectContext` with the absolute folder and validated OPS metadata. `SecretStore` exposes context-aware `Get`, `Set`, and `Delete` operations. Adapters choose stable setting IDs as secret keys and should never print or log credential values.
