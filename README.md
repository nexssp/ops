# Nexss OPS

**Nexss OPS** is a Go toolkit for inspecting Go application actions and NFlow programs, then generating backend routing and TypeScript integration pieces. It builds on [Nexss Flow](https://github.com/nexssp/flow), Kernel, and Transport.

## Requirements

- Go 1.27.5 or later
- Node.js 22 or later and npm
- [Task](https://taskfile.dev/) for the repository workflows

## Install the command-line tools

The Go commands embed Flow Studio and Action Studio assets generated from their frontend sources. Install from a source checkout so both bundles are built before Go compiles the commands:

```sh
git clone https://github.com/nexssp/ops.git
cd ops
task install
```

Ensure `$(go env GOBIN)` (or `$(go env GOPATH)/bin` when `GOBIN` is unset) is on your `PATH`.

- `nexssp` provides OPS analysis, backend and SDK generation, and UI scaffolding.
- `nexss` provides the Nexss Flow command-line runtime.

To build binaries from a checkout:

```sh
task build
task build:bin
./bin/nexssp help
```

Raw `go build` and module-proxy `go install ...@version` do not run the frontend build. Use the Task targets, or run `task frontend:build` before a direct Go command.

## `nexssp` commands

Run `nexssp help` for the full syntax and options. The main commands are:

```sh
# Inspect Go sources and report actions, routes, structs, and diagnostics
nexssp analyze --scan ./path/to/go/module
nexssp actions --scan ./path/to/go/module

# Generate a Flow/Kernel HTTP backend from explicitly routed actions
nexssp backend --scan . --out app/backend_server_gen.go --package app

# Generate TypeScript and Zod SDK files (default output: ui/src/lib)
nexssp sdk --scan .

# Generate only the public API client files into this API folder
nexssp sdk api ./ui/src/lib/_gen/api

# Use an explicit public surface when routes are registered dynamically
nexssp sdk api ./ui/src/lib/_gen/api --scan ./actions --api-manifest ./sdk-api.json

# Scaffold the SvelteKit UI or the Studio route
nexssp ui:init
nexssp ui:studio

# Open the standalone local Studio for a Flow program
nexssp studio ./app.nflow

# Configure a project or run its readiness-gated deploy adapter
nexssp setup --project ./path/to/project
nexssp dev setup --project ./path/to/project
nexssp dev --project ./path/to/project
nexssp deploy --project ./path/to/project
nexssp env update --project ./path/to/project
nexssp env undo --project ./path/to/project
nexssp project --project ./path/to/native-project
```

The [project setup and adapter contract](docs/project-setup.md) documents the v1 `_nexss.yml` setup metadata, generic terminal flow, native secret-store boundary, adapter protocol, and optional native-menu launcher. The [shared VPS deployment guide](docs/vps-deployment.md) covers the built-in deploy adapter, environment-only update/undo, verified PostgreSQL backup, code rollback, and example project manifests. KSeF and Boost can be opened from `nexssp project` through their existing native menus; those menus remain the source of truth for project-specific deploy, environment, backup, and rollback actions.

`ops.development.setup` and `ops.development.start` are optional local commands in the same manifest. `nexssp dev setup` prepares dependencies and `nexssp dev` runs the start command from the project directory; neither contacts a deployment target.

The NFlow API/UI manifests under `examples/vps/nflow` are scaffold-only, not deployable configuration. The current `nflow_backend` checkout has no root `_nexss.yml` or production deploy/backup workflow; its Taskfile covers local UI checks/build, NFlow checks, migrations, and HTTP/NATS service starts. A real manifest, API release path, UI build/serve path, dependency-aware readiness check, and verified backup hook are still needed; see [the NFlow scaffold notes](docs/vps-deployment.md#nflow-vps-example-scaffold-only). The examples record the intended Turnstile contract: API `AUTH_TURNSTILE_ENABLED` defaults to `true`, maps to UI `PUBLIC_TURNSTILE_ENABLED` (true/on by default), and `PUBLIC_TURNSTILE_SITE_KEY` is required only while enabled.

`nexssp backend` builds its route table from action contracts: it mounts only Go actions and NFlow pipelines that explicitly declare HTTP routes. Use `--exclude-action <name>` or `--exclude-pipeline <name>` to leave a route out. OPS does not invent routes or action implementations; application code supplies the registered actions and their Flow bundles to the generated server.

`nexssp studio [file.nflow]` is a separate local Svelte editor for a Flow entrypoint and its local `@include` modules. Studio uses Flow's compiler source index for the file tree, delegates Validate and Run to `nexssp flow`, and uses Flow's native explain plan output. The server binds only to loopback; running a flow executes it on the local machine with the current user's permissions. `nexssp ui:studio` remains the command that scaffolds the existing app-embedded Studio route.

For a hands-on example, see the [incident-triage Studio walkthrough](examples/studio-incident-triage/README.md), which uses an entrypoint, two included `.nflow` modules, and a sample JSON payload.

The SDK generator inspects the selected source tree and preserves user-edited extension files by default. Use `nexssp sdk --force` only when you intend to overwrite those generated outputs. The UI scaffold derives its display/package name from the current project directory and does not require a named system's API contract. Generated transport clients do not assume authentication or call token-refresh endpoints; add auth only in the application, with caller-supplied headers or a custom fetcher.

When an NFlow HTTP pipeline binds `:request-schema` or `:response-schema`, the public SDK types and endpoint signatures come from those NFlow `@schema` declarations rather than conflicting Go-AST DTOs. Response schemas may be a declared `@schema`, a supported scalar, or a top-level array such as `[]Widget` or `[]string`; the array is emitted as an array, not wrapped in an object. Bodyless routes stay argument-free, and unsupported or unresolved contracts—including untyped fields such as `any`—are reported before any files are written instead of being widened or silently omitted. Routes without explicit NFlow boundary schemas continue to use their analyzed action contracts.

In an NFlow `@schema`, `Field! string` makes the property required in generated TypeScript and Zod, but still allows the empty string; add `validate:"required"` when the value must also be non-empty.

For route factories or APIs whose public surface differs from the scanned server routes, `nexssp sdk api --api-manifest <file.json>` uses the manifest's `actions` array as the complete public API surface. Each entry uses the analyzer action-contract fields (`name`, `method`, `path`, `req_type`, `res_type`, and optional metadata such as `roles`, `features`, `raw`, and `multipart`); `sdk_method_name` can preserve an established TypeScript method name. The manifest may add routes that are created dynamically and omits scanned routes not intended for the public SDK. Raw routes marked with `blob_response: true` emit `Promise<Blob>` methods through the configurable blob fetcher; raw non-blob and streaming routes remain metadata-only. Request/response DTOs still need to be present in the selected source roots or supplied as explicit contract fields, and normal public-contract validation still applies.

**Existing UI scaffolds:** `nexssp ui:init` now emits a generic SvelteKit shell and no longer generates the legacy login/auth/client/router templates. Existing files are preserved unless `--force` is used; migrate or remove obsolete files yourself, and back up local edits before forcing replacements.

## Run a Flow program

`nexss` and `nexssp flow` both run `.nflow` programs through Flow's native bundles:

```sh
nexss run path/to/program.nflow
# or
nexssp flow path/to/program.nflow
```

## Development

Install the repository tools and inspect available tasks:

```sh
go install github.com/go-task/task/v3/cmd/task@latest
task setup
task
```

Task-managed Go build, test, lint, vet, and install commands build both embedded Studio bundles first. To build them explicitly:

```sh
task frontend:build
```

To rebuild only the Flow Studio bundle:

```sh
task frontend:build:flow-studio
```

Common checks:

```sh
task build
task test
task pre-push
task ci
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for the contributor workflow and [SECURITY.md](SECURITY.md) for vulnerability reporting.
