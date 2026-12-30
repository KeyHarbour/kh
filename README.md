# KeyHarbour CLI (`kh`)

[![Go CI](https://github.com/KeyHarbour/cli/actions/workflows/go-ci.yml/badge.svg?branch=main)](https://github.com/KeyHarbour/cli/actions/workflows/go-ci.yml)
[![Latest Release](https://img.shields.io/github/v/release/KeyHarbour/cli?sort=semver)](https://github.com/KeyHarbour/cli/releases)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL%20v3-blue.svg)](https://github.com/KeyHarbour/cli/blob/main/LICENSE)
[![Security Scanning](https://github.com/KeyHarbour/cli/actions/workflows/go-ci.yml/badge.svg?branch=main&event=push)](https://github.com/KeyHarbour/cli/security)
[![Dependabot enabled](https://img.shields.io/badge/Dependabot-enabled-025e8c?logo=dependabot)](https://github.com/KeyHarbour/cli/blob/main/.github/dependabot.yml)

The official command-line interface for KeyHarbour, a secure, self-hosted Terraform backend and state management platform.

## Command Structure

```text
kh auth        Authenticate and manage identity
  login          Save token and endpoint to ~/.kh/config
  whoami         Show current authenticated identity

kh tf          Terraform state management
  state          Inspect and manage states
    ls             List all states
    show           Show a state's full Terraform JSON
  version        Manage statefile versions for a workspace
    ls             List all versions
    last           Show the latest version
    get            Download a specific version by UUID
    push           Upload a new version
    rm             Delete a specific version
    rm-all         Delete all versions for a workspace
  sync           Migrate state between backends
  init           Scaffold a Terraform project for KeyHarbour

kh project     Inspect Key-Harbour projects
kh workspace   Inspect and manage project workspaces
kh kv          Manage key/value pairs in a workspace
kh config      Manage CLI configuration
kh license     Manage software license records
kh completion  Generate shell completion scripts
```

---

## Installation

### From Binary (Recommended)

Download the latest release for your platform from the Releases page.

### Using Go

```zsh
go install github.com/key-harbour/kh/cmd/kh@latest
```

### Build from Source

```zsh
git clone https://github.com/key-harbour/workspace.git
cd workspace/cli
make build
# Binary is available at ./bin/kh
```

---

## Authentication

```zsh
# Save token and endpoint to ~/.kh/config
kh auth login --token <your-api-token> --endpoint https://app.keyharbour.ca/api/v2

# Prefer --token-stdin: --token puts the secret in argv and your shell history
printf '%s' "$KH_TOKEN" | kh auth login --token-stdin --endpoint https://app.keyharbour.ca/api/v2

# Pass --org (or set KH_ORG) to verify the token as part of logging in
kh auth login --token <your-api-token> --endpoint https://app.keyharbour.ca/api/v2 --org <org-uuid>

# Or use environment variables (recommended for CI)
export KH_TOKEN="your-api-token"
export KH_ENDPOINT="https://app.keyharbour.ca/api/v2"

# Verify your session
kh auth whoami
```

Token verification is org-scoped, so `login` can only check the token when an
organization is known — from `--org`, `KH_ORG`, or an existing config. Without
one the token is saved but reported as **not verified**, rather than as a
success it cannot vouch for.

---

## Quick Start: New Project

Scaffold a new Terraform project configured for KeyHarbour:

```zsh
mkdir my-infrastructure && cd my-infrastructure

kh tf init \
  --name "demo-infra" \
  --env "production" \
  --module "aws-vpc" \
  --workspace <workspace-uuid> \
  --backend http
```

This generates `backend.tf` and `backend.hcl` pre-configured for your project. The generated `backend.hcl` points Terraform at the KeyHarbour state backend:

```hcl
address        = "https://app.keyharbour.ca/statefiles/v1/<workspace-uuid>/production"
lock_address   = "https://app.keyharbour.ca/statefiles/v1/<workspace-uuid>/production"
unlock_address = "https://app.keyharbour.ca/statefiles/v1/<workspace-uuid>/production"
lock_method    = "PUT"
unlock_method  = "DELETE"
username       = "kh"
```

`--env` must match an environment of your KeyHarbour project. `--workspace` defaults to `KH_WORKSPACE`; without either, `backend.hcl` contains a `YOUR_WORKSPACE_UUID` placeholder to replace. Supply your token with `export TF_HTTP_PASSWORD=<your-kh-token>`, then run `terraform init -backend-config=backend.hcl`.

---

## Command Reference

### Syncing State (`kh tf sync`)

Bidirectional state transfer between any supported backends.

**Sources** (`--from`): `local`, `http`, `tfc`, `keyharbour`
**Destinations** (`--to`): `keyharbour`, `local`, `http`, `tfc` (default: `keyharbour`)

```zsh
# From local file to KeyHarbour
kh tf sync --from=local --local-path ./terraform.tfstate --kh-project <uuid> --kh-workspace <workspace-uuid>

# From HTTP backend to KeyHarbour
kh tf sync --from=http --http-url https://old-backend.com/state --kh-project <uuid> --kh-workspace <workspace-uuid>

# From Terraform Cloud to KeyHarbour (auto-create workspace if needed)
kh tf sync --from=tfc --tfc-src-org <org> --tfc-src-workspace <ws> --kh-project <uuid> --kh-create-workspace

# From KeyHarbour to local file
kh tf sync --from=keyharbour --kh-src-project <uuid> --kh-src-workspace <workspace-uuid> \
  --to=local --local-out ./backup.tfstate

# From KeyHarbour to Terraform Cloud
kh tf sync --from=keyharbour --kh-src-project <uuid> --kh-src-workspace <workspace-uuid> \
  --to=tfc --tfc-dest-org <org> --tfc-dest-workspace <ws>

# Between two KeyHarbour workspaces
kh tf sync --from=keyharbour --kh-src-project <proj1> --kh-src-workspace <ws1-uuid> \
  --to=keyharbour --kh-project <proj2> --kh-workspace <ws2-uuid> --kh-create-workspace

# Dry-run: preview what will be synced without writing
kh tf sync --from=tfc --tfc-src-org <org> --tfc-src-workspace <ws> --dry-run

# Generate kh_backend.tf.sample after a successful sync
kh tf sync --from=local --local-path ./terraform.tfstate --kh-project <uuid> --kh-workspace <workspace-uuid> \
  --kh-gen-backend --kh-env production

# Hold the Terraform state lock on the destination workspace for the whole run
kh tf sync --from=local --local-path ./terraform.tfstate --kh-project <uuid> --kh-workspace <workspace-uuid> \
  --kh-env production --lock
```

**Notes:**

- Use `{workspace}` and `{key}` placeholders in `--local-out` for batch `--to=local` exports.
- `--to=http` writes one state to `--http-dest-url`. Sync several states one at a time.
- TFC authentication uses `TF_API_TOKEN` or `TF_TOKEN_app_terraform_io` env vars (or `--tfc-src-token` / `--tfc-dest-token` flags).
- `--lock` locks every KeyHarbour workspace the run reads from or writes to, before anything is listed, and releases them at the end. It needs `--kh-src-env` for a KeyHarbour source, and `--kh-workspace <workspace-uuid>` plus `--kh-env` for a KeyHarbour destination.

#### Encrypted Backups

`--encrypt` encrypts state files written to disk with AES-256-GCM, on your machine, before they are written. The key never reaches KeyHarbour. It uses the same key as `kh kv --encrypt`: `KH_ENCRYPTION_KEY`, `KH_ENCRYPTION_KEY_FILE`, or `--encryption-key-file`.

```zsh
# Generate a key and keep it apart from the backups
openssl rand -hex 32 > ~/.kh/backup.key && chmod 600 ~/.kh/backup.key
export KH_ENCRYPTION_KEY=$(cat ~/.kh/backup.key)

# Back up a workspace to an encrypted file
kh tf sync --from=keyharbour --kh-src-project <uuid> --kh-src-workspace <workspace-uuid> \
  --to=local --local-out "./backups/{workspace}.tfstate.enc" --encrypt

# Restore the backup into a workspace
kh tf sync --from=local --local-path ./backups/prod.tfstate.enc --encrypt \
  --kh-project <uuid> --kh-workspace <workspace-uuid>

# Or pass the key as a file path (implies --encrypt)
kh tf sync --from=local --local-path ./backups/prod.tfstate.enc --encryption-key-file ~/.kh/backup.key \
  --kh-project <uuid> --kh-workspace <workspace-uuid>
```

- With `--to=local`, `kh` encrypts the output files. With `--from=local`, it decrypts the input files, and a directory source picks up `*.tfstate.enc` files only.
- `--encrypt` needs exactly one local side: it refuses a run where both `--from` and `--to` are local, or neither is.
- Without `--encrypt`, `kh` refuses to read an encrypted file, so an encrypted backup is never uploaded as state.
- Files are written with `0600` permissions. A file has a versioned `KHENC` header, a random nonce and an authenticated ciphertext: a wrong key or a modified file fails decryption.
- Keep the key apart from the backups and test a restore regularly. Without the key, a backup cannot be recovered.

---

### State Locking and Verification (`kh tf state`)

Locks use the same Terraform state lock as `terraform plan` and `apply`, and cover the whole workspace. `--environment` must name an environment of the workspace's project.

```zsh
# Lock a workspace (prints the lock ID)
kh tf state lock --workspace <workspace-uuid> --environment prod --reason "maintenance"

# Release it; kh refuses if a different lock is held
kh tf state unlock --workspace <workspace-uuid> --environment prod <lock-id>

# Release whatever lock is held
kh tf state unlock --workspace <workspace-uuid> --environment prod --force

# Check the latest statefile is a well-formed Terraform v4 state
kh tf state verify --workspace <workspace-uuid>

# Check a specific version matches a local state file (lineage, serial, SHA256)
kh tf state verify <statefile-uuid> --against ./terraform.tfstate
```

To list or read statefiles, use `kh tf version` below.

---

### Statefile Versions (`kh tf version`)

Commands acting on the workspace collection (`ls`, `last`, `push`, `rm-all`) require `--project` and `--workspace`.
Commands acting on a specific version (`get`, `rm`) only need the statefile UUID.

```zsh
# List all versions for a workspace
kh tf version ls --project <uuid> --workspace <uuid>

# Show the latest version
kh tf version last --project <uuid> --workspace <uuid>
kh tf version last --project <uuid> --workspace <uuid> --raw
kh tf version last --project <uuid> --workspace <uuid> --output json

# Download a specific version
kh tf version get <statefile-uuid>
kh tf version get <statefile-uuid> --raw
kh tf version get <statefile-uuid> --output json

# Upload a new version
kh tf version push --project <uuid> --workspace <uuid> --file ./terraform.tfstate
kh tf version push --project <uuid> --workspace <uuid> --file ./terraform.tfstate --output json
terraform state pull | kh tf version push --project <uuid> --workspace <workspace-uuid> --stdin

# Delete a specific version (irreversible)
kh tf version rm <statefile-uuid> --force

# Delete all versions for a workspace (irreversible)
kh tf version rm-all --project <uuid> --workspace <uuid> --force
```

---

### Project Management (`kh project`)

```zsh
kh project ls --org <org-uuid>
kh project show <project-uuid>
kh project show <project-uuid> --output json
kh project create <name> --org <org-uuid> --environment production
kh project create <name> --org <org-uuid> --environment production --environment staging --description "..."
kh project update <project-uuid> --name new-name
kh project update <project-uuid> --environment production --environment staging
```

`--org` accepts the organization UUID; falls back to `KH_ORG`.

`update` sends only the flags you pass, so a rename leaves environments alone, and `--environment` replaces the whole list. The KeyHarbour API does not apply environment names on `create` or `update` yet ([KeyHarbourApi#19](https://github.com/KeyHarbour/KeyHarbourApi/issues/19)). `kh` checks the project afterwards and prints a warning when they are missing; until the API is fixed, add environments in the KeyHarbour web app.

---

### Workspace Management (`kh workspace`)

```zsh
kh workspace ls --project <uuid>
kh workspace show <workspace-uuid> --project <uuid>
kh workspace create <name> --project <uuid>
kh workspace update <workspace-uuid> --project <uuid> --name <new-name>
kh workspace delete <workspace-uuid> --project <uuid> --force
```

---

### Key/Value Management (`kh kv`)

Commands acting on the workspace collection (`ls`, `set`) require `--workspace` (workspace UUID).
Commands acting on a specific key (`get`, `update`, `delete`) only need the key name.

Request field mapping for `set` and `update`:

| Input source | Sent multipart field |
| --- | --- |
| Positional value (`kh kv set KEY value`) | `value` |
| `--value <value>` (update) | `value` |
| `--value-file <path>` | `value_file` |

```zsh
# List all key/value pairs
kh kv ls --workspace <uuid>

# Get a key (--reveal to show private values)
kh kv get MY_KEY
kh kv get MY_API_TOKEN --reveal
kh kv get CERT --output-file ./cert.pem

# Create a key
# Positional/--value sends `value`; --value-file sends `value_file`
kh kv set MY_KEY my-value --workspace <uuid>
kh kv set MY_SECRET s3cr3t --workspace <uuid> --private
kh kv set MY_TEMP value --workspace <uuid> --expires-in 30d
kh kv set MY_TEMP value --workspace <uuid> --expires-at 2026-12-31T00:00:00Z
kh kv set CERT --value-file ./cert.pem --workspace <uuid>
kh kv set ONE_SHOT secret --workspace <uuid> --one-time-only   # deleted after first GET

# Update a key
# Positional/--value sends `value`; --value-file sends `value_file`
kh kv update MY_KEY new-value
kh kv update MY_KEY --value new-value
kh kv update MY_KEY --value-file ./cert.pem
kh kv update MY_KEY new-value --expires-in 7d
kh kv update MY_KEY --value new-value --one-time-only

# Delete a key
kh kv delete MY_KEY --force

# Inject all workspace KVs into the current shell
eval $(kh kv env --workspace <workspace-uuid>)

# Inject only keys prefixed with KH_ENV_, stripping the prefix
# KH_ENV_DATABASE_URL → DATABASE_URL, KH_ENV_API_KEY → API_KEY
eval $(kh kv env --workspace <workspace-uuid> --prefix KH_ENV_)

# Write a .env file
kh kv env --workspace <uuid> --format dotenv > .env
kh kv env --workspace <uuid> --prefix KH_ENV_ --format dotenv > .env

# Run a command with workspace KVs in its environment (safer than eval)
kh kv run --workspace <workspace-uuid> -- terraform apply
kh kv run --workspace <workspace-uuid> --prefix KH_ENV_ -- terraform apply
kh kv run --workspace <uuid> --environment staging -- ./deploy.sh
```

#### Client-Side Encryption

Values can be encrypted with AES-256-GCM before being sent to the server. The key never leaves the client.

```zsh
# Generate a key
openssl rand -hex 32 > ~/.kh/enc.key && chmod 600 ~/.kh/enc.key

# Store encrypted / retrieve decrypted via environment variable (recommended)
export KH_ENCRYPTION_KEY=$(cat ~/.kh/enc.key)
kh kv set DB_PASSWORD s3cr3t --workspace <uuid> --encrypt
kh kv get DB_PASSWORD --encrypt

# Or pass the key as a file path
kh kv set DB_PASSWORD s3cr3t --workspace <uuid> --encryption-key-file ~/.kh/enc.key
kh kv get DB_PASSWORD --encryption-key-file ~/.kh/enc.key
export KH_ENCRYPTION_KEY_FILE=~/.kh/enc.key
```

---

### License Management (`kh license`)

Manage software applications, their instances, licensees, and team members.

#### Applications

```zsh
kh license ls
kh license show <uuid>
kh license create "Terraform Cloud" --short-name tfc --owner ops --vendor HashiCorp \
  --tier Plus --seats 50 --renewal-date 2027-01-01 --unit-cost 4.99
kh license update <uuid> --status disabled --unit-cost 5.99
kh license delete <uuid> --force
```

#### Instances (deployments of an application)

```zsh
kh license instance ls <app-uuid>
kh license instance show <instance-uuid>
kh license instance create <app-uuid> "Production" --short-name prod --owner ops \
  --renewal-date 2027-01-01 --seats 25 --unit-cost 4.99
kh license instance update <instance-uuid> --status disabled --seats 50
kh license instance delete <instance-uuid> --force
```

#### Licensees (users assigned to an instance)

```zsh
kh license licensee ls <instance-uuid>
kh license licensee show <licensee-uuid>
kh license licensee add <instance-uuid> <member-uuid>
kh license licensee update <licensee-uuid> --status inactive
kh license licensee delete <licensee-uuid> --force
```

#### Team Members (organisation-wide member registry)

```zsh
kh license team-member ls
kh license team-member show <uuid>
kh license team-member add <uuid>
kh license team-member update <uuid> --manager-uuid <manager-uuid>
kh license team-member delete <uuid> --force
```

#### Bulk Import from CSV

```zsh
# Import team members — required column: uuid
# Optional column: manager_uuid
kh license users import members.csv
```

---

## Configuration

### Environment Variables

| Variable | Description |
| -------- | ----------- |
| `KH_ENDPOINT` | API base URL (e.g. `https://app.keyharbour.ca/api/v2`) |
| `KH_TOKEN` | API token for authentication |
| `KH_PROJECT` | Default project UUID |
| `KH_WORKSPACE` | Default workspace UUID or name |
| `KH_ORG` | Default organization slug |
| `KH_CONCURRENCY` | Parallelism for sync operations (default: 4) |
| `KH_OUTPUT` | Default output format: `table` or `json` |
| `KH_DEBUG` | Set to `1` for verbose debug logs |
| `KH_INSECURE` | Set to `1` to skip TLS certificate verification (dev/test only) |
| `KH_ENCRYPTION_KEY` | Hex-encoded 256-bit AES key for client-side encryption of KV values and `kh tf sync` backups (used with `--encrypt`) |
| `KH_ENCRYPTION_KEY_FILE` | Path to a file containing the hex-encoded 256-bit AES key (used with `--encryption-key-file`, and by `kh tf sync --encrypt` when `KH_ENCRYPTION_KEY` is not set) |

Priority order: config file < environment variable < CLI flag.

### Config File

```zsh
kh config set endpoint https://app.keyharbour.ca/api/v2
kh config set project <uuid>
kh config get project
```

Configuration is stored at `~/.config/kh/config`.

---

## CI/CD Integration

```yaml
# Example: Bitbucket Pipelines
image: deniscdevops/keyharbour-cli:latest

pipelines:
  branches:
    master:
      - step:
          script:
            - export KH_TOKEN=$KH_API_TOKEN
            - export KH_ENDPOINT=https://app.keyharbour.ca/api/v2
            - export KH_PROJECT=<project-uuid>
            - kh tf version push --workspace prod --file ./terraform.tfstate
```

### Exit Codes

| Code | Meaning |
| ---- | ------- |
| `0` | Success |
| `2` | Partial success |
| `3` | Validation error |
| `4` | Authentication error |
| `5` | Backend I/O error |
| `6` | Lock error |

---

## Troubleshooting

### Workspace Name Validation Errors

Workspace names must be alphanumeric only (no hyphens or underscores). The CLI auto-sanitizes names during `sync` with a warning.

### Token Expiration

```zsh
kh auth login --token <new-token> --endpoint https://app.keyharbour.ca/api/v2
```

### Debug Mode

```zsh
kh tf sync --from=local --path ./state.tfstate --debug
# or
export KH_DEBUG=1
```

---

## License

This project is licensed under the GNU Affero General Public License v3.0 (AGPL-3.0).

See [LICENSE](LICENSE) for the full license text.
