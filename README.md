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

- `nexssops` provides OPS analysis, backend and SDK generation, and UI scaffolding.
- `nexss` provides the Nexss Flow command-line runtime.

To build binaries from a checkout:

```sh
task build
task build:bin
./bin/nexssops help
```

Raw `go build` and module-proxy `go install ...@version` do not run the frontend build. Use the Task targets, or run `task frontend:build` before a direct Go command.

## `nexssops` commands

Run `nexssops help` for the full syntax and options. The main commands are:

Check the installed version with `nexssops version` or `nexssops --version`.

```sh
# Inspect Go sources and report actions, routes, structs, and diagnostics
nexssops analyze --scan ./path/to/go/module
nexssops actions --scan ./path/to/go/module

# Generate a Flow/Kernel HTTP backend from explicitly routed actions
nexssops backend --scan . --out app/backend_server_gen.go --package app

# Generate TypeScript and Zod SDK files (default output: ui/src/lib)
nexssops sdk --scan .

# Generate only the public API client files into this API folder
nexssops sdk api ./ui/src/lib/_gen/api

# Use an explicit public surface when routes are registered dynamically
nexssops sdk api ./ui/src/lib/_gen/api --scan ./actions --api-manifest ./sdk-api.json

# Scaffold the SvelteKit UI or the Studio route
nexssops ui:init
nexssops ui:studio

# Open the standalone local Studio for a Flow program
nexssops studio ./app.nflow

# Configure a project or run its readiness-gated deploy adapter
nexssops setup --project ./path/to/project
nexssops dev setup --project ./path/to/project
nexssops dev --project ./path/to/project
nexssops deploy --project ./path/to/project
nexssops env example --write
nexssops env example > .env.example
nexssops env update --project ./path/to/project
nexssops env undo --project ./path/to/project
nexssops project --project ./path/to/native-project

# Inspect recent local failed-command diagnostics
nexssops log
nexssops log latest
nexssops log show <log-id>
```

Failed local build and remote deployment/backup commands are recorded in the user's NexssOPS configuration directory, not in the project. `nexssops log` lists the newest 25 failures; `latest` or `show <log-id>` displays the selected sanitized command and bounded output. On Unix, the log directory and files use mode 0700 and 0600; on Windows, they inherit the user configuration directory's ACLs. Output received alongside private stdin is omitted.

To avoid repeating `--project`, add `nexss.ops.config.yml` beside your project folder with `project_dir: ./path/to/project`. Project commands then use that selection from the workspace folder; a local `nexss.ops.yml` takes precedence and OPS does not search parent folders.

The [project setup and adapter contract](docs/project-setup.md) documents manifest setup and adapter behavior. See [VPS command workflows](docs/vps-deployment.md) for common setup, deployment, rollback, backup, runtime-environment, and maintenance commands. KSeF continues to use its native operations menu. Boost uses its `nexss.ops.yml` manifest for shared release deployment; Boost-specific environment, database-provisioning/schema, and pricing procedures remain in Boost.

`ops.development.setup` and `ops.development.start` are optional local commands in the same manifest. `nexssops dev setup` prepares dependencies and `nexssops dev` runs the start command from the project directory; neither contacts a deployment target.

The NFlow API/UI manifests under `examples/vps/nflow` are scaffolds, not deployable configuration or the current `nflow_backend` project.

`nexssops backend` builds its route table from action contracts: it mounts only Go actions and NFlow pipelines that explicitly declare HTTP routes. Use `--exclude-action <name>` or `--exclude-pipeline <name>` to leave a route out. OPS does not invent routes or action implementations; application code supplies the registered actions and their Flow bundles to the generated server.

`nexssops studio [file.nflow]` is a separate local Svelte editor for a Flow entrypoint and its local `@include` modules. Studio uses Flow's compiler source index for the file tree, delegates Validate and Run to `nexssops flow`, and uses Flow's native explain plan output. The server binds only to loopback; running a flow executes it on the local machine with the current user's permissions. `nexssops ui:studio` remains the command that scaffolds the existing app-embedded Studio route.

For a hands-on example, see the [incident-triage Studio walkthrough](examples/studio-incident-triage/README.md), which uses an entrypoint, two included `.nflow` modules, and a sample JSON payload.

The SDK generator inspects the selected source tree and preserves user-edited extension files by default. Use `nexssops sdk --force` only when you intend to overwrite those generated outputs. The UI scaffold derives its display/package name from the current project directory and does not require a named system's API contract. Generated transport clients do not assume authentication or call token-refresh endpoints; add auth only in the application, with caller-supplied headers or a custom fetcher.

For an NFlow HTTP pipeline, a typed `@pipeline` signature is the public SDK contract: request and response types come from its named schema selections rather than conflicting Go-AST DTOs. Supported response types include declared `@schema` values, scalars, and arrays such as `[]Widget` or `[]string`; arrays remain arrays. A bodyless signature such as `@pipeline list(): ListResponse` generates an argument-free client method. The legacy `:request-schema` and `:response-schema` modifiers remain supported for unsigned pipelines; when a signature and modifiers are both present, their types must agree. Unsupported or unresolved contracts—including untyped fields such as `any`—are reported before files are written instead of being widened or silently omitted. Unsigned routes without boundary schema modifiers continue to use their analyzed action contracts.

In an NFlow `@schema`, `Field! string` makes the property required in generated TypeScript and Zod, but still allows the empty string; add `validate:"required"` when the value must also be non-empty.

For route factories or APIs whose public surface differs from the scanned server routes, `nexssops sdk api --api-manifest <file.json>` uses the manifest's `actions` array as the complete public API surface. Each entry uses the analyzer action-contract fields (`name`, `method`, `path`, `req_type`, `res_type`, and optional metadata such as `roles`, `features`, `raw`, and `multipart`); `sdk_method_name` can preserve an established TypeScript method name. The manifest may add routes that are created dynamically and omits scanned routes not intended for the public SDK. Raw routes marked with `blob_response: true` emit `Promise<Blob>` methods through the configurable blob fetcher; raw non-blob and streaming routes remain metadata-only. Request/response DTOs still need to be present in the selected source roots or supplied as explicit contract fields, and normal public-contract validation still applies.

**Existing UI scaffolds:** `nexssops ui:init` now emits a generic SvelteKit shell and no longer generates the legacy login/auth/client/router templates. Existing files are preserved unless `--force` is used; migrate or remove obsolete files yourself, and back up local edits before forcing replacements.

## Run a Flow program

`nexss` and `nexssops flow` both run `.nflow` programs through Flow's native bundles:

```sh
nexss run path/to/program.nflow
# or
nexssops flow path/to/program.nflow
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
