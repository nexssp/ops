# Project setup and deployment

The OPS project contract gives projects one generic setup and deployment entry point while keeping app-specific behavior in adapters. A folder describes settings and provider links in `_nexss.yml`; the adapter validates project-specific rules, stores credentials, reports readiness, and performs that project's deploy steps.

## Add setup metadata to `_nexss.yml`

```yaml
project:
  name: sample-service
  # Optional: share keyring values with another manifest/component.
  secret_namespace: sample-auth

ops:
  version: 1
  adapter: sample-service
  setup:
    providers:
      - id: database
        name: PostgreSQL documentation
        url: https://www.postgresql.org/docs/
    settings:
      - id: DATABASE_URL
        label: Database connection string
        description: Used by the service at runtime.
        type: string
        required: true
        secret: true
        provider: database
      - id: BASE_URL
        label: Public service URL
        type: url
        required: true
      - id: DATA_DIR
        label: Local data directory
        type: string
        required: false
```

The `ops.version` value is required and currently must be `1`. Adapter-backed projects require a lowercase `ops.adapter` identifier. Provider and setting IDs must be unique. Provider URLs must be absolute HTTP or HTTPS links without embedded credentials. OPS validates only its own section and leaves other existing sections such as `sdk` and `deploy` for their existing consumers. Unknown keys inside `ops` are rejected to catch configuration typos. `project.secret_namespace` is optional; use the same explicit namespace in separate manifests only when they intentionally share keyring values. Without it, project folders remain isolated.

For a project that already has a safe interactive operations workflow, `ops.native_menu.run` can declare its executable and arguments as an array. This launcher-only mode omits both `ops.adapter` and `ops.deployment`; the shared CLI runs the command from the manifest directory and streams the terminal directly, without a shell or adapter-protocol lookup. Generic lifecycle commands are rejected with guidance to use `nexssp project`. The native workflow remains responsible for its own status, confirmations, credentials, deploy, backup, and rollback behavior.

```yaml
ops:
  version: 1
  native_menu:
    run: ["powershell.exe", "-NoProfile", "-File", "ops-menu.ps1"]
```

Supported field types are `string`, `url`, `email`, `integer`, and `boolean`. The manifest contains metadata only, never setting values. A `secret: true` setting is entered without terminal echo and passed to the adapter as a transient value. A non-secret `default` can supply a validated initial value. `required_when` can make an otherwise optional setting required when a declared non-secret boolean setting has a specified value. Optional settings support three distinct actions: keep the current value, set a new value, or explicitly clear it. `0` consistently means back or exit.

## Commands

```sh
nexssp setup
nexssp setup --project ./path/to/project
nexssp dev setup
nexssp dev
nexssp deploy
nexssp deploy --project ./path/to/project
nexssp env update
nexssp env undo
nexssp project
nexssp project --project ./path/to/native-project
nexssp backup
nexssp rollback
```

Without `--project`, OPS reads `_nexss.yml` from the current folder only; it does not search parent folders. `setup` shows provider links and readiness, validates proposed values, and calls the adapter only after the user reviews and confirms. Exiting or cancelling before confirmation leaves project and secret storage unchanged. Values are never displayed in the review summary. If the manifest declares launcher-only `ops.native_menu`, `nexssp project` launches that workflow; individual generic lifecycle commands are not mapped to native actions.

`deploy` checks readiness first and does not call the deploy operation while any required check is missing, invalid, or warning. A deploy call is always an explicit `nexssp deploy` action. For a VPS project with an external systemd environment, `nexssp env update` writes the configured runtime environment, restarts the existing service, and verifies health without building or switching code. `nexssp env undo` restores the one-step previous environment and likewise leaves code unchanged. Static build-time settings need a new release. Both commands accept `--help`.

An optional `ops.development` section declares local `setup` commands and one `start` command. Run them with `nexssp dev setup` and `nexssp dev`; they execute as argument arrays from within the project tree and do not contact a deployment target.

Backup and code rollback are separate confirmed recovery actions; OPS shows readiness status but does not block either action solely because a normal readiness check is red. A VPS manifest can use a verified built-in PostgreSQL custom-format snapshot or its own backup hook. Code rollback does not imply database restore. Each adapter remains responsible for validating its target and reporting action failures.

## Adapter executable

OPS includes a built-in shared VPS adapter for `ops.adapter: vps`. See [Shared VPS deployment](vps-deployment.md) for target setup, deploy, environment-only update/undo, verified PostgreSQL backup, code rollback, and Go/PHP/NFlow examples. KSeF and Boost use the built-in launcher-only `ops.native_menu` mode; their native CloudPanel and Bun procedures remain the sources of truth. For other adapter IDs such as `sample-service`, install an adapter executable named `nexssp-adapter-sample-service` on `PATH`. The CLI derives this fixed executable name from the validated adapter ID; it does not run a shell, accept a manifest-provided command path for an adapter, or auto-install custom adapters. A custom adapter is a separately installed program the user or project owner has chosen to make available.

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

`Configure` receives explicit `set`, `keep`, and `clear` operations and the absolute project directory. It must validate all values before applying any changes, write ordinary configuration atomically where practical, and avoid partial secret writes. If an apply cannot be completed safely, roll back changes where possible and return a stable `project.AdapterError` code such as `apply_partial`; the CLI reports the code without echoing the values. A failure after partial writes cannot be made globally atomic across an arbitrary project filesystem and the host keyring, so each adapter must define its rollback behavior clearly.

`Readiness` is read-only and returns value-free checks. Each setting's check is marked required according to its declared requirement, including `required_when` conditions resolved from the current boolean setting or its default. A required check must be `ready` to allow setup to keep that value or to allow deployment. Adapters may add other checks such as database connectivity or migration state. Check IDs and status values are validated, and messages must not include secrets or provider response bodies.

## Secret storage

The default `SecretStore` implementation uses the host's native credential facility through [go-keyring](https://github.com/zalando/go-keyring): macOS Keychain, Windows Credential Manager, and Linux/BSD Secret Service over D-Bus. Secrets are namespaced by adapter, project name, and absolute project directory, so two project folders do not share the same keys. Moving a project folder creates a different namespace. There is no plaintext-file fallback.

Linux requires an active Secret Service implementation, commonly GNOME Keyring. Headless servers may not have one; in that case setup fails before prompting and asks the owner to make a Secret Service available or provide a separately reviewed backend. The shared CLI does not write credentials to `_nexss.yml`, shell profiles, or temporary files.

## Implementing an adapter

The Go API lives in package `github.com/nexssp/ops/project`. An adapter implements `ID`, `Configure`, `Readiness`, and `Deploy`; each method receives a `ProjectContext` with the absolute folder and validated OPS metadata. `SecretStore` exposes context-aware `Get`, `Set`, and `Delete` operations. Adapters choose stable setting IDs as secret keys and should never print or log credential values.
