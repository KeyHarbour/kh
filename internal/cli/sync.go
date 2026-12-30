package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/KeyHarbour/kh/internal/backend"
	"github.com/KeyHarbour/kh/internal/config"
	"github.com/KeyHarbour/kh/internal/khclient"
	"github.com/KeyHarbour/kh/internal/kherrors"
	"github.com/KeyHarbour/kh/internal/logging"
	"github.com/KeyHarbour/kh/internal/output"
	"github.com/KeyHarbour/kh/internal/state"
	"github.com/KeyHarbour/kh/internal/stateencrypt"
	"github.com/KeyHarbour/kh/internal/workerpool"

	"github.com/spf13/cobra"
)

func newSyncCmd() *cobra.Command {
	// Source flags
	var from string
	var localPath string
	var httpURL string
	var tfcOrg string
	var tfcWorkspace string
	var tfcHost string
	var tfcToken string

	// Destination flags
	var to string
	var outPath string
	var destHTTPURL string
	var destTFCOrg string
	var destTFCWorkspace string
	var destTFCHost string
	var destTFCToken string

	// KeyHarbour specific
	var project string
	var workspace string
	var env string
	var createWorkspace bool
	var srcWorkspace string // for --from=keyharbour
	var srcProject string   // for --from=keyharbour
	var stateID string      // for --from=keyharbour with specific state

	// Output flags
	var genBackend bool
	var destEnv string

	// Operation flags
	var dryRun bool
	var verifyChecksum bool
	var overwrite bool
	var lock bool
	var verifyAfterUpload bool
	var workspacePattern string
	var concurrency int
	var idempotencyKey string

	// Encryption of local files
	var encrypt bool
	var encryptionKeyFile string

	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Sync Terraform state between backends",
		Long: `Sync reads state from a source backend and writes it to a destination backend.

Sources  (--from): local, http, tfc, keyharbour
Destinations (--to): keyharbour, local, http, tfc  (default: keyharbour)

Examples:
  # From local file to KeyHarbour
  kh tf sync --from=local --local-path=./terraform.tfstate --kh-project=<uuid> --kh-workspace=prod

  # From Terraform Cloud to KeyHarbour (auto-create workspace)
  kh tf sync --from=tfc --tfc-src-org=my-org --tfc-src-workspace=ws-name --kh-project=<uuid> --kh-create-workspace

  # From KeyHarbour to local file
  kh tf sync --from=keyharbour --kh-src-project=<uuid> --kh-src-workspace=prod --to=local --local-out=./backup.tfstate

  # From KeyHarbour to Terraform Cloud
  kh tf sync --from=keyharbour --kh-src-project=<uuid> --kh-src-workspace=ws1 \
    --to=tfc --tfc-dest-org=my-org --tfc-dest-workspace=ws-name

  # From HTTP backend to local file
  kh tf sync --from=http --http-url=https://old-backend.com/state --to=local --local-out=./imported.tfstate

  # Between two KeyHarbour workspaces
  kh tf sync --from=keyharbour --kh-src-project=<proj1> --kh-src-workspace=ws1 \
    --to=keyharbour --kh-project=<proj2> --kh-workspace=ws2

  # Dry-run: preview what would be synced
  kh tf sync --from=tfc --tfc-src-org=my-org --tfc-src-workspace=ws --kh-project=<uuid> --dry-run

  # Back up a KeyHarbour workspace to an encrypted file (key in KH_ENCRYPTION_KEY)
  kh tf sync --from=keyharbour --kh-src-project=<uuid> --kh-src-workspace=prod \
    --to=local --local-out=./backups/{workspace}.tfstate.enc --encrypt

  # Restore an encrypted backup into a workspace
  kh tf sync --from=local --local-path=./backups/prod.tfstate.enc --encrypt \
    --kh-project=<uuid> --kh-workspace=prod

Encryption (--encrypt or --encryption-key-file):
  Local files are encrypted with AES-256-GCM on this machine. With --to=local the
  output files are encrypted; with --from=local the input files are decrypted, and
  a directory source picks up *.tfstate.enc files. The key is 64 hex characters
  (256 bits), read from KH_ENCRYPTION_KEY, KH_ENCRYPTION_KEY_FILE or
  --encryption-key-file, and never leaves this machine. Generate one with:
  openssl rand -hex 32
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.LoadWithEnv()
			if err != nil {
				return kherrors.ErrConfigLoad.Wrapf(err, "failed to load configuration: %s", err)
			}
			targetWorkspaceRef := workspaceRefOrEnv(workspace, cfg)
			concurrency = normalizeConcurrency(concurrency, cfg.Concurrency)

			printer := output.Printer{Format: outputFormat, W: cmd.OutOrStdout()}

			// Validate source
			if from == "" {
				return kherrors.ErrMissingFlag.New("--from is required (local|http|tfc|keyharbour)")
			}

			// Default destination to keyharbour for backward compatibility
			if to == "" {
				to = "keyharbour"
			}

			// Encryption applies to local files only, in one direction per run.
			var encKey *[32]byte
			if encrypt || encryptionKeyFile != "" {
				switch {
				case from == "local" && to == "local":
					return kherrors.ErrInvalidValue.New("--encrypt cannot be used when both --from and --to are local: run one sync to decrypt, another to encrypt")
				case from != "local" && to != "local":
					return kherrors.ErrInvalidValue.New("--encrypt applies to local files: use it with --to=local (encrypt a backup) or --from=local (restore one)")
				}
				encKey, err = resolveSyncEncryptionKey(encrypt, encryptionKeyFile, cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				if to == "local" && !strings.HasSuffix(outPath, ".enc") {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: name encrypted backups *%s so a directory restore picks them up\n", stateencrypt.Extension)
				}
			}

			// Setup workspace pattern regex if provided
			var wsRE *regexp.Regexp
			if workspacePattern != "" {
				wsRE, err = regexp.Compile(workspacePattern)
				if err != nil {
					return kherrors.ErrInvalidValue.Wrapf(err, "invalid --local-workspace-pattern: %s", err)
				}
			}

			ctx := cmd.Context()
			client := khclient.New(cfg)

			// Setup Reader
			var r backend.Reader
			var khReader *backend.KeyHarbourReader
			switch from {
			case "local":
				if localPath == "" {
					return kherrors.ErrMissingFlag.New("--local-path is required for --from=local")
				}
				lr := backend.NewLocalReader(localPath, wsRE)
				if encKey != nil {
					lr.Suffix = stateencrypt.Extension
				}
				r = lr
			case "http":
				if httpURL == "" {
					return kherrors.ErrMissingFlag.New("--http-url is required for --from=http")
				}
				r = backend.NewHTTPReader(httpURL)
			case "tfc":
				if tfcOrg == "" {
					tfcOrg = os.Getenv("TF_CLOUD_ORGANIZATION")
				}
				if tfcWorkspace == "" {
					tfcWorkspace = os.Getenv("TF_WORKSPACE")
				}
				if tfcToken == "" {
					if v := os.Getenv("TF_API_TOKEN"); v != "" {
						tfcToken = v
					} else if v := os.Getenv("TF_TOKEN_app_terraform_io"); v != "" {
						tfcToken = v
					}
				}
				if tfcOrg == "" || tfcWorkspace == "" || tfcToken == "" {
					return kherrors.ErrMissingFlag.New("--tfc-src-org, --tfc-src-workspace and a token (TF_API_TOKEN/TF_TOKEN_app_terraform_io) are required for --from=tfc")
				}
				r = backend.NewTFCReader(tfcHost, tfcOrg, tfcWorkspace, tfcToken)
			case "keyharbour":
				if cfg.Token == "" {
					return kherrors.ErrMissingToken.New("not logged in: KH_TOKEN is missing")
				}
				khReader = backend.NewKeyHarbourReader(client, srcProject, srcWorkspace, stateID, env)
				r = khReader
			default:
				return kherrors.ErrInvalidValue.Newf("unsupported --from: %s (supported: local,http,tfc,keyharbour)", from)
			}

			// Setup Writer
			var w backend.Writer
			var destProj *khclient.Project
			switch to {
			case "keyharbour":
				if cfg.Token == "" {
					return kherrors.ErrMissingToken.New("not logged in: KH_TOKEN is missing")
				}
				projectRef := projectRefOrEnv(project, cfg)
				if projectRef == "" {
					return kherrors.ErrMissingFlag.New("--kh-project is required for --to=keyharbour")
				}
				proj, err := resolveProjectRef(ctx, client, projectRef)
				if err != nil {
					return err
				}
				destProj = &proj
				w = backend.NewKeyHarbourWriter(client, destProj.UUID, targetWorkspaceRef, createWorkspace)
			case "local":
				if outPath == "" {
					return kherrors.ErrMissingFlag.New("--local-out is required for --to=local")
				}
				w = &backend.LocalWriter{}
			case "http":
				if destHTTPURL == "" {
					return kherrors.ErrMissingFlag.New("--http-dest-url is required for --to=http")
				}
				headers := map[string]string{}
				if idempotencyKey != "" {
					headers["Idempotency-Key"] = idempotencyKey
				}
				w = backend.NewHTTPWriterWithHeaders(destHTTPURL, headers)
			case "tfc":
				if destTFCOrg == "" {
					if v := os.Getenv("TF_CLOUD_ORGANIZATION"); v != "" {
						destTFCOrg = v
					}
				}
				if destTFCWorkspace == "" {
					destTFCWorkspace = os.Getenv("TF_WORKSPACE")
				}
				if destTFCToken == "" {
					if v := os.Getenv("TF_API_TOKEN"); v != "" {
						destTFCToken = v
					} else if v := os.Getenv("TF_TOKEN_app_terraform_io"); v != "" {
						destTFCToken = v
					}
				}
				if destTFCHost == "" {
					destTFCHost = "https://app.terraform.io"
				}
				if destTFCOrg == "" || destTFCWorkspace == "" || destTFCToken == "" {
					return kherrors.ErrMissingFlag.New("--tfc-dest-org, --tfc-dest-workspace and a token are required for --to=tfc")
				}
				w = backend.NewTFCWriter(destTFCHost, destTFCOrg, destTFCWorkspace, destTFCToken)
			default:
				return kherrors.ErrInvalidValue.Newf("unsupported --to: %s (supported: keyharbour,local,http,tfc)", to)
			}

			// Locks are taken before listing so the whole run, enumeration
			// included, is covered. KeyHarbour locks per workspace.
			if lock && !dryRun {
				release, err := acquireSyncLocks(ctx, cmd, client, syncLockPlan{
					from: from, to: to, srcReader: khReader, srcEnv: env,
					destWorkspace: targetWorkspaceRef, destEnv: destEnv,
				})
				if err != nil {
					return err
				}
				defer release()
			}

			// List objects from source
			fetchCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			objs, err := r.List(fetchCtx)
			if err != nil {
				return kherrors.ErrBackendIO.Wrapf(err, "failed to list source objects: %s", err)
			}
			if len(objs) == 0 {
				return kherrors.ErrBackendIO.New("no state files found in source")
			}

			logging.Debugf("Found %d objects in source", len(objs))

			// Validate workspace constraints
			if to == "keyharbour" && targetWorkspaceRef != "" && len(objs) > 1 {
				return kherrors.ErrInvalidValue.Newf("source has %d items but --workspace specified a single target. Remove --workspace to infer names, or ensure source has only 1 item.", len(objs))
			}

			// Workspace names are sanitized to alphanumerics before use, so two
			// distinct source names can collapse onto the same target.
			if to == "keyharbour" && targetWorkspaceRef == "" {
				names := make([]string, 0, len(objs))
				for _, obj := range objs {
					if obj.Workspace != "" {
						names = append(names, obj.Workspace)
					}
				}
				if err := checkWorkspaceNameCollisions(names); err != nil {
					return err
				}
			}

			// --http-dest-url is a single URL: several states would overwrite each other.
			if to == "http" && len(objs) > 1 {
				return kherrors.ErrInvalidValue.Newf("--to=http writes to a single URL but the source has %d states; sync them one at a time", len(objs))
			}

			if to == "local" && len(objs) > 1 {
				paths := map[string]struct{}{}
				for _, obj := range objs {
					resolvedPath, err := resolveLocalOutputPath(outPath, obj)
					if err != nil {
						return kherrors.ErrInvalidValue.Wrapf(err, "invalid --local-out path: %s", err)
					}
					if _, exists := paths[resolvedPath]; exists {
						return kherrors.ErrInvalidValue.New("--to=local with multiple objects requires unique output paths; use --local-out with {workspace} or {key} placeholders")
					}
					paths[resolvedPath] = struct{}{}
				}
			}

			if dryRun {
				summary := map[string]interface{}{
					"action":      "sync",
					"from":        from,
					"to":          to,
					"count":       len(objs),
					"dry_run":     true,
					"concurrency": concurrency,
					"encrypted":   encKey != nil,
				}
				if to == "keyharbour" && destProj != nil {
					summary["project"] = destProj.Name
					summary["workspace"] = targetWorkspaceRef
					summary["environment"] = env
				}
				items := make([]map[string]interface{}, len(objs))
				for i, obj := range objs {
					items[i] = map[string]interface{}{
						"key":       obj.Key,
						"workspace": obj.Workspace,
						"size":      obj.Size,
					}
				}
				summary["items"] = items
				if printer.Format == "json" {
					return printer.JSON(summary)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Dry run: %d state(s) would be synced from %s to %s\n", len(objs), from, to)
				for _, obj := range objs {
					fmt.Fprintf(cmd.OutOrStdout(), "  %s (%d bytes)\n", obj.Key, obj.Size)
				}
				return nil
			}

			// Process objects with concurrency
			results := workerpool.RunContext(ctx, objs, concurrency, func(obj backend.Object) error {
				// Read data
				data, meta, err := r.Get(ctx, obj.Key)
				if err != nil {
					// Distinguish "deleted while we were running" from a generic
					// read failure: the object was present at List time, so a 404
					// here means someone removed it mid-run. Reporting that as a
					// plain read error sends people looking for the wrong problem.
					var apiErr khclient.APIError
					if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
						return kherrors.ErrNotFound.Wrapf(err,
							"%s was listed but no longer exists — it was deleted after the sync started", obj.Key)
					}
					return fmt.Errorf("failed to read %s: %w", obj.Key, err)
				}

				// Verify checksum if requested
				if verifyChecksum && meta.Checksum != "" {
					calc := state.SHA256Hex(data)
					if calc != meta.Checksum {
						return fmt.Errorf("checksum mismatch for %s", meta.Key)
					}
				}

				// Decrypt local input. Never forward an encrypted file as state.
				if from == "local" {
					switch {
					case encKey != nil:
						data, err = stateencrypt.Decrypt(*encKey, data)
						if err != nil {
							return fmt.Errorf("cannot decrypt: %w", err)
						}
					case stateencrypt.IsEncrypted(data):
						return fmt.Errorf("file is an encrypted backup: add --encrypt (KH_ENCRYPTION_KEY) or --encryption-key-file")
					}
				}

				// Determine write key based on destination
				writeKey := obj.Key
				switch to {
				case "keyharbour":
					// Use workspace name for KeyHarbour
					targetWorkspaceName := targetWorkspaceRef
					if targetWorkspaceName == "" {
						if obj.Workspace != "" {
							targetWorkspaceName = obj.Workspace
						} else {
							return fmt.Errorf("cannot determine target workspace for %s (use --workspace)", obj.Key)
						}
						targetWorkspaceName, err = validateAndSanitizeWorkspaceName(targetWorkspaceName, cmd.ErrOrStderr())
						if err != nil {
							return err
						}
					}
					writeKey = targetWorkspaceName
				case "local":
					writeKey, err = resolveLocalOutputPath(outPath, obj)
					if err != nil {
						return fmt.Errorf("invalid --local-out path: %w", err)
					}
				case "http":
					// An empty key makes the writer use --http-dest-url. The source
					// key is a local path or the source URL, never the destination.
					writeKey = ""
				}

				// Encrypt local output
				payload := data
				if to == "local" && encKey != nil {
					payload, err = stateencrypt.Encrypt(*encKey, data)
					if err != nil {
						return fmt.Errorf("cannot encrypt: %w", err)
					}
				}

				// Write
				logging.Debugf("Writing %s to %s (key=%s, %d bytes, encrypted=%t)", obj.Key, to, writeKey, len(payload), encKey != nil && to == "local")
				written, err := w.Put(ctx, writeKey, payload, overwrite)
				if err != nil {
					return fmt.Errorf("failed to write %s: %w", writeKey, err)
				}

				// Verify after upload for HTTP destinations
				if verifyAfterUpload && to == "http" && written.Checksum != "" {
					calc := state.SHA256Hex(data)
					if calc != written.Checksum {
						return fmt.Errorf("upload verification failed for %s: checksum mismatch", writeKey)
					}
				}

				logging.Debugf("Successfully synced %s -> %s (%d bytes)", obj.Key, writeKey, len(data))
				return nil
			})

			// Collect results
			successes := 0
			failures := []map[string]string{}
			for i, res := range results {
				if res.Err != nil {
					failures = append(failures, map[string]string{
						"key":   objs[i].Key,
						"error": res.Err.Error(),
					})
				} else {
					successes++
				}
			}

			summary := map[string]interface{}{
				"action":    "sync",
				"from":      from,
				"to":        to,
				"total":     len(objs),
				"success":   successes,
				"failed":    len(failures),
				"encrypted": encKey != nil,
			}
			if len(failures) > 0 {
				summary["failures"] = failures
			}

			if printer.Format == "json" {
				if len(failures) > 0 {
					if err := printer.JSON(summary); err != nil {
						return err
					}
					return kherrors.ErrPartialFailure.Newf("%d/%d operations failed", len(failures), len(objs))
				}
				return printer.JSON(summary)
			}

			// Human-readable output
			fmt.Fprintf(cmd.OutOrStdout(), "Synced %d/%d from %s to %s\n", successes, len(objs), from, to)
			if len(failures) > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "%d failure(s):\n", len(failures))
				for _, f := range failures {
					fmt.Fprintf(cmd.OutOrStdout(), "  %s: %s\n", f["key"], f["error"])
				}
				return kherrors.ErrPartialFailure.Newf("%d/%d operations failed", len(failures), len(objs))
			}

			if genBackend && to == "keyharbour" && destProj != nil {
				wsName := workspace
				if wsName == "" && len(objs) == 1 {
					wsName = objs[0].Workspace
				}
				if wsName == "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "skipping --kh-gen-backend: cannot determine workspace name (use --workspace)\n")
				} else {
					genCtx, genCancel := context.WithTimeout(ctx, 10*time.Second)
					defer genCancel()
					ws, err := resolveWorkspaceRef(genCtx, client, destProj.UUID, wsName)
					if err != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "skipping --kh-gen-backend: could not resolve workspace: %v\n", err)
					} else if blocked, existing := backendSampleBlocked("."); blocked {
						fmt.Fprintf(cmd.ErrOrStderr(), "skipping --kh-gen-backend: %s already exists\n", existing)
					} else if werr := writeBackendSample("kh_backend.tf.sample", cfg.Endpoint, ws.UUID, destEnv); werr != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not write kh_backend.tf.sample: %v\n", werr)
					} else {
						fmt.Fprintf(cmd.OutOrStdout(), "Backend sample written to kh_backend.tf.sample\n")
						fmt.Fprintf(cmd.OutOrStdout(), "  Set your token: export TF_HTTP_PASSWORD=<your-kh-token>\n")
						fmt.Fprintf(cmd.OutOrStdout(), "  Rename to kh_backend.tf, then: terraform init -reconfigure\n")
					}
				}
			}

			return nil
		},
	}

	// Source flags
	cmd.Flags().StringVar(&from, "from", "", "Source backend: local|http|tfc|keyharbour")
	cmd.Flags().StringVar(&localPath, "local-path", "", "Local file or directory for --from=local")
	cmd.Flags().StringVar(&httpURL, "http-url", "", "Source URL for --from=http")
	cmd.Flags().StringVar(&tfcOrg, "tfc-src-org", "", "Terraform Cloud organization for source (or TF_CLOUD_ORGANIZATION)")
	cmd.Flags().StringVar(&tfcWorkspace, "tfc-src-workspace", "", "Terraform Cloud workspace for source (or TF_WORKSPACE)")
	cmd.Flags().StringVar(&tfcHost, "tfc-src-host", "https://app.terraform.io", "Terraform Cloud host URL for source")
	cmd.Flags().StringVar(&tfcToken, "tfc-src-token", "", "Terraform Cloud API token for source (or TF_API_TOKEN/TF_TOKEN_app_terraform_io)")
	cmd.Flags().StringVar(&srcProject, "kh-src-project", "", "Source KeyHarbour project (for --from=keyharbour)")
	cmd.Flags().StringVar(&srcWorkspace, "kh-src-workspace", "", "Source KeyHarbour workspace (for --from=keyharbour)")
	cmd.Flags().StringVar(&stateID, "kh-src-state-id", "", "Specific state ID (for --from=keyharbour)")
	cmd.Flags().StringVar(&env, "kh-src-env", "", "Filter statefiles by environment name (for --from=keyharbour)")

	// Destination flags
	cmd.Flags().StringVar(&to, "to", "", "Destination backend: keyharbour|local|http|tfc (default: keyharbour)")
	cmd.Flags().StringVar(&project, "kh-project", "", "Target KeyHarbour project (for --to=keyharbour) (or KH_PROJECT)")
	cmd.Flags().StringVar(&workspace, "kh-workspace", "", "Target KeyHarbour workspace (for --to=keyharbour) (or KH_WORKSPACE)")
	cmd.Flags().BoolVar(&createWorkspace, "kh-create-workspace", false, "Create workspace if it does not exist (for --to=keyharbour)")
	cmd.Flags().StringVar(&outPath, "local-out", "", "Output path for --to=local (supports {workspace} and {key} templates)")
	cmd.Flags().StringVar(&destHTTPURL, "http-dest-url", "", "Destination URL for --to=http")
	cmd.Flags().StringVar(&destTFCOrg, "tfc-dest-org", "", "Terraform Cloud organization for destination (or TF_CLOUD_ORGANIZATION)")
	cmd.Flags().StringVar(&destTFCWorkspace, "tfc-dest-workspace", "", "Terraform Cloud workspace for destination (or TF_WORKSPACE)")
	cmd.Flags().StringVar(&destTFCHost, "tfc-dest-host", "https://app.terraform.io", "Terraform Cloud host URL for destination")
	cmd.Flags().StringVar(&destTFCToken, "tfc-dest-token", "", "Terraform Cloud API token for destination (or TF_API_TOKEN/TF_TOKEN_app_terraform_io)")

	// Operation flags
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview actions without writing")
	cmd.Flags().BoolVar(&verifyChecksum, "verify-checksum", false, "Verify checksums during sync")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "Allow overwriting existing files/states")
	cmd.Flags().BoolVar(&lock, "lock", false, "Hold the Terraform state lock on the KeyHarbour source and destination workspaces for the whole run (needs --kh-src-env / --kh-workspace and --kh-env)")
	cmd.Flags().BoolVar(&verifyAfterUpload, "verify-after-upload", true, "Verify upload for HTTP destinations")
	cmd.Flags().StringVar(&workspacePattern, "local-workspace-pattern", "", "Workspace regex filter (for --from=local)")
	cmd.Flags().IntVar(&concurrency, "concurrency", 0, "Parallelism for operations (defaults from KH_CONCURRENCY)")
	cmd.Flags().StringVar(&idempotencyKey, "http-idempotency-key", "", "Idempotency-Key header (for --to=http)")
	cmd.Flags().BoolVar(&genBackend, "kh-gen-backend", false, "Write kh_backend.tf.sample after a successful sync to keyharbour")
	cmd.Flags().BoolVar(&encrypt, "encrypt", false, "Encrypt --to=local output or decrypt --from=local input with AES-256-GCM (key from KH_ENCRYPTION_KEY or KH_ENCRYPTION_KEY_FILE)")
	cmd.Flags().StringVar(&encryptionKeyFile, "encryption-key-file", "", "Path to a file holding the hex-encoded 256-bit key; implies --encrypt")
	cmd.Flags().StringVar(&destEnv, "kh-env", "", "Destination environment name, used by --lock and in the --kh-gen-backend address (for --to=keyharbour)")

	return cmd
}

func normalizeConcurrency(flagValue, configValue int) int {
	resolved := flagValue
	if resolved == 0 {
		resolved = configValue
	}
	if resolved == 0 {
		resolved = 4
	}
	if resolved < 1 {
		return 1
	}
	if resolved > 64 {
		return 64
	}
	return resolved
}

func resolveLocalOutputPath(template string, obj backend.Object) (string, error) {
	// filepath.Base strips any directory separators from backend-supplied
	// values so a malicious workspace name like "../../etc" cannot write
	// outside the intended directory.
	resolved := template
	resolved = strings.ReplaceAll(resolved, "{workspace}", filepath.Base(obj.Workspace))
	resolved = strings.ReplaceAll(resolved, "{key}", filepath.Base(obj.Key))

	// Reject paths that still contain ".." after cleaning (e.g. the
	// template itself attempted directory traversal).
	clean := filepath.Clean(resolved)
	if strings.Contains(clean, ".."+string(filepath.Separator)) || strings.HasSuffix(clean, "..") {
		return "", fmt.Errorf("resolved output path %q contains directory traversal", clean)
	}
	return clean, nil
}

// syncLockPlan is what acquireSyncLocks needs to work out which KeyHarbour
// workspaces a sync touches.
type syncLockPlan struct {
	from, to      string
	srcReader     *backend.KeyHarbourReader
	srcEnv        string
	destWorkspace string
	destEnv       string
}

type workspaceLock struct {
	workspace, environment string
}

// acquireSyncLocks locks every KeyHarbour workspace the sync reads from or
// writes to, and returns a func that releases them. If any lock is refused,
// the ones already taken are released before returning the error.
func acquireSyncLocks(ctx context.Context, cmd *cobra.Command, client *khclient.Client, plan syncLockPlan) (func(), error) {
	if plan.from != "keyharbour" && plan.to != "keyharbour" {
		return nil, kherrors.ErrInvalidValue.New("--lock requires --from=keyharbour or --to=keyharbour")
	}
	var targets []workspaceLock
	if plan.from == "keyharbour" {
		if plan.srcEnv == "" {
			return nil, kherrors.ErrMissingFlag.New("--lock with --from=keyharbour requires --kh-src-env")
		}
		ws, err := plan.srcReader.WorkspaceUUID(ctx)
		if err != nil {
			return nil, kherrors.ErrBackendIO.Wrapf(err, "cannot resolve source workspace to lock: %s", err)
		}
		targets = append(targets, workspaceLock{ws, plan.srcEnv})
	}
	if plan.to == "keyharbour" {
		if !looksLikeUUID(plan.destWorkspace) {
			return nil, kherrors.ErrMissingFlag.New("--lock with --to=keyharbour requires --kh-workspace <workspace-uuid>")
		}
		if plan.destEnv == "" {
			return nil, kherrors.ErrMissingFlag.New("--lock with --to=keyharbour requires --kh-env")
		}
		if len(targets) == 0 || !strings.EqualFold(targets[0].workspace, plan.destWorkspace) {
			targets = append(targets, workspaceLock{plan.destWorkspace, plan.destEnv})
		}
	}

	info := newLockInfo("kh-sync", fmt.Sprintf("kh tf sync --from=%s --to=%s", plan.from, plan.to))
	var held []workspaceLock
	release := func() {
		// Release even if the run's context was cancelled.
		relCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, l := range held {
			if _, err := client.UnlockWorkspace(relCtx, l.workspace, l.environment, info.ID); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not release lock %s on workspace %s: %v\n", info.ID, l.workspace, err)
			}
		}
	}
	for _, t := range targets {
		if err := client.LockWorkspace(ctx, t.workspace, t.environment, info); err != nil {
			release()
			return nil, lockConflictError(err, t.workspace)
		}
		held = append(held, t)
		logging.Debugf("Locked workspace %s (lock ID %s)", t.workspace, info.ID)
	}
	return release, nil
}

// backendSampleBlocked returns true if any kh_backend.{hcl,tf,tf.sample} file
// already exists in dir, along with the path that blocked it.
func backendSampleBlocked(dir string) (bool, string) {
	for _, name := range []string{"kh_backend.hcl", "kh_backend.tf", "kh_backend.tf.sample"} {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return true, p
		}
	}
	return false, ""
}

// environmentPlaceholder stands in for the environment name in generated
// backend configs when it is not known at generation time.
const environmentPlaceholder = "YOUR_ENVIRONMENT"

// writeBackendSample generates a kh_backend.tf.sample Terraform HTTP backend config.
// The token is intentionally omitted; users must supply it via TF_HTTP_PASSWORD or
// by setting the password field manually — never store credentials in source-controlled files.
func writeBackendSample(outPath, endpoint, workspaceUUID, environment string) error {
	envStep := ""
	if environment == "" {
		environment = environmentPlaceholder
		envStep = fmt.Sprintf("#   0. Replace %s in the addresses with an environment of the project\n", environmentPlaceholder)
	}
	addr := terraformBackendAddress(endpoint, workspaceUUID, environment)
	content := fmt.Sprintf(`# Generated by kh — %s
#
# To switch your Terraform workspace to KeyHarbour:
%s#   1. Rename this file to kh_backend.tf
#   2. Set your API token: export TF_HTTP_PASSWORD=<your-kh-token>
#      (do NOT hardcode the token in this file — keep it out of version control)
#   3. Run: terraform init -reconfigure

terraform {
  backend "http" {
    address        = %q
    lock_address   = %q
    unlock_address = %q
    lock_method    = "PUT"
    unlock_method  = "DELETE"
    username       = "kh"
    # password is read from TF_HTTP_PASSWORD environment variable
  }
}
`, time.Now().Format("2006-01-02"), envStep, addr, addr, addr)
	return os.WriteFile(outPath, []byte(content), 0o600)
}
