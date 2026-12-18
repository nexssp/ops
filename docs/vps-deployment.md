# VPS command workflows

```sh
# Run lifecycle commands from the folder with nexss.ops.yml.
# Elsewhere, add --project ./path/to/project; vps:init uses the current folder.
# The VPS and its services must already exist.

# Set up once
nexssops vps:init                         # optional manifest scaffold
nexssops target                           # configure the private VPS target
nexssops target trust-host-key            # verify the fingerprint first
nexssops setup                            # enter project settings and secrets
nexssops settings                         # review or edit saved settings
nexssops providers list
nexssops status

# Deploy in one workflow
nexssops deploy                           # build, upload, activate after confirmation

# Or run release phases separately
nexssops build                            # clean tree; exactly one vX.Y.Z tag at HEAD
nexssops upload [<release>]               # specify an ID or choose a built release
nexssops activate                         # choose an uploaded release

# Roll back code
nexssops rollback                         # choose an installed release; no DB restore

# Backups require a PostgreSQL snapshot or project backup hook in the manifest
nexssops backup create                    # snapshot or configured project hook
nexssops backup list                      # verified OPS PostgreSQL snapshots
nexssops backup download                  # choose snapshot; saves to target-profile folder
# Database restore is project-specific; OPS has no generic restore command.

# If a build, deployment, or backup command fails, inspect its local diagnostics
nexssops log                               # list recent failed commands
nexssops log latest                        # display the newest failure
nexssops log show <log-id>                 # display one selected failure

# Update only the runtime environment
nexssops env review
nexssops env import
nexssops env apply
nexssops env undo

# Inspect or clean up releases
nexssops releases list
nexssops releases cleanup                 # preview and confirm candidates

# Local development and guided menu
nexssops dev setup
nexssops dev start
nexssops project

# Generate a local environment file or template
nexssops env example --write              # creates a new .env
nexssops env example > .env.example

# NFlow manifests under examples/vps/nflow are scaffolds, not deployable config.
```
