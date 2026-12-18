package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// StagedReleaseRecord describes one complete verified incoming OPS upload.
type StagedReleaseRecord struct {
	ID         string
	StagedUnix int64
	Size       int64
	SHA256     string
}

// StagedReleaseClient exposes read-only staged upload inventory.
type StagedReleaseClient interface {
	ListStagedReleases(context.Context, ProjectContext) ([]StagedReleaseRecord, error)
}

// SelectedReleaseRollbackClient rolls code back to an explicitly selected retained release.
type SelectedReleaseRollbackClient interface {
	RollbackRelease(context.Context, ProjectContext, string) error
}

func (client VPSAdapterClient) ListStagedReleases(ctx context.Context, project ProjectContext) ([]StagedReleaseRecord, error) {
	if project.Manifest.OPS.Adapter != "vps" || project.Manifest.OPS.Deployment == nil {
		return nil, fmt.Errorf("staged release inventory requires a manifest using ops.adapter: vps")
	}
	_, profile, binding, err := (SharedVPSAdapter{ProfilesPath: client.ProfilesPath, NewTargetSecretStore: client.NewTargetSecretStore, Driver: client.Driver}).target(project)
	if err != nil {
		return nil, err
	}
	return client.releaseDriver().ListStagedReleases(ctx, profile.SSH, binding.Root)
}

func (driver *VPSReleaseDriver) ListStagedReleases(ctx context.Context, sshConfig VPSSSHConfig, root string) ([]StagedReleaseRecord, error) {
	if !path.IsAbs(root) {
		return nil, fmt.Errorf("invalid remote release root")
	}
	incoming := path.Join(root, "incoming")
	program := `set -eu; incoming=` + shellQuote(incoming) + `; if [ -L "$incoming" ] || { [ -e "$incoming" ] && [ ! -d "$incoming" ]; }; then exit 2; fi
if [ -d "$incoming" ]; then
  for dir in "$incoming"/*; do
    [ -e "$dir" ] || [ -L "$dir" ] || continue
    [ -d "$dir" ] && [ ! -L "$dir" ] || continue
    id=${dir##*/}; case "$id" in *[!A-Za-z0-9_.-]*|'') continue ;; esac
    case "$id" in
      ????????) case "$id" in *[!a-z0-9]*) continue ;; esac ;;
      v*) printf '%s\n' "$id" | grep -Eq '^v(0|[1-9][0-9]{0,62})\.(0|[1-9][0-9]{0,62})\.(0|[1-9][0-9]{0,62})$' || continue ;;
      *) case "$id" in ????????T??????Z-????????|????????????????????????????????????????|????????????????????????????????????????????????????????????????) ;; *) continue ;; esac ;;
    esac
    archive="$dir/release.tar.gz"; sum="$archive.sha256"; partial="$archive.partial"
    [ ! -e "$partial" ] && [ ! -L "$partial" ] || continue
    [ -f "$archive" ] && [ ! -L "$archive" ] && [ -f "$sum" ] && [ ! -L "$sum" ] || continue
    expected=$(awk 'NR==1 {print $1}' "$sum" 2>/dev/null) || continue
    case "$expected" in *[!0-9a-f]*|'') continue ;; esac
    [ "${#expected}" -eq 64 ] || continue
    [ "$(cat "$sum" 2>/dev/null)" = "$expected  release.tar.gz" ] || continue
    actual=$(sha256sum "$archive" | awk '{print $1}') || continue
    [ "$actual" = "$expected" ] || continue
    size=$(wc -c < "$archive" | tr -d '[:space:]'); staged=$(stat -c %Y -- "$archive")
    case "$size:$staged" in *[!0-9:]*) continue ;; esac
    printf '%s\t%s\t%s\t%s\n' "$id" "$staged" "$size" "$expected"
	  done
	fi`
	output, err := driver.ssh(ctx, sshConfig, program, nil, nil, true)
	if err != nil {
		return nil, fmt.Errorf("read remote staged release inventory over strict-host SSH (check target reachability, host-key trust, and incoming-directory access): %w", err)
	}
	records, err := ParseStagedReleaseInventory(string(output))
	if err != nil {
		return nil, err
	}
	return records, nil
}

// ParseStagedReleaseInventory parses metadata-only TSV emitted by the remote inventory script.
func ParseStagedReleaseInventory(text string) ([]StagedReleaseRecord, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	seen := make(map[string]bool)
	var records []StagedReleaseRecord
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 || !safeReleaseIDPattern.MatchString(fields[0]) || seen[fields[0]] {
			return nil, fmt.Errorf("remote staged release inventory is invalid")
		}
		seen[fields[0]] = true
		staged, e1 := strconv.ParseInt(fields[1], 10, 64)
		size, e2 := strconv.ParseInt(fields[2], 10, 64)
		if e1 != nil || e2 != nil || staged < 0 || size < 1 || !isSHA256Digest(fields[3]) {
			return nil, fmt.Errorf("remote staged release inventory is invalid")
		}
		records = append(records, StagedReleaseRecord{ID: fields[0], StagedUnix: staged, Size: size, SHA256: fields[3]})
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].StagedUnix == records[j].StagedUnix {
			return records[i].ID > records[j].ID
		}
		return records[i].StagedUnix > records[j].StagedUnix
	})
	return records, nil
}

func (client VPSAdapterClient) RollbackRelease(ctx context.Context, project ProjectContext, releaseID string) error {
	if project.Manifest.OPS.Adapter != "vps" || project.Manifest.OPS.Deployment == nil {
		return fmt.Errorf("selected rollback requires a manifest using ops.adapter: vps")
	}
	config, profile, binding, err := (SharedVPSAdapter{ProfilesPath: client.ProfilesPath, NewTargetSecretStore: client.NewTargetSecretStore, Driver: client.Driver}).target(project)
	if err != nil {
		return err
	}
	artifact, err := loadBuiltArtifact(project, releaseID)
	if err != nil {
		return fmt.Errorf("selected retained release has no matching private local artifact and plan")
	}
	digest := sha256.Sum256(artifact)
	clear(artifact)
	digestText := hex.EncodeToString(digest[:])
	if err := verifyReleasePlanTarget(project, releaseID, profile, binding); err != nil {
		return err
	}
	secrets, err := client.projectSecretStore(project)
	if err != nil {
		return err
	}
	values, err := (SharedVPSAdapter{ProfilesPath: client.ProfilesPath, NewTargetSecretStore: client.NewTargetSecretStore, Driver: client.Driver}).runtimeValues(ctx, project, secrets, profile, selectedTargetProfileName(project, config))
	if err != nil {
		return err
	}
	return client.releaseDriver().RollbackTo(ctx, project, profile, binding, values, releaseID, digestText)
}

func (driver *VPSReleaseDriver) RollbackTo(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, values map[string]string, releaseID, expectedDigest string) error {
	deployment := project.Manifest.OPS.Deployment
	if deployment == nil {
		return fmt.Errorf("deployment manifest is missing")
	}
	if !safeReleaseIDPattern.MatchString(releaseID) || !isSHA256Digest(expectedDigest) {
		return fmt.Errorf("invalid selected release rollback request")
	}
	if deployment.Runtime.Kind == "systemd" && deployment.Runtime.SystemdScope == "user" {
		if err := driver.checkUserService(ctx, profile.SSH, effectiveRuntimeServiceName(deployment.Runtime, binding.Service)); err != nil {
			return fmt.Errorf("site-user systemd manager or service is unavailable")
		}
	}
	if err := driver.validatePublicRoot(ctx, profile.SSH, deployment.Runtime, binding); err != nil {
		return fmt.Errorf("external public root is unsafe, unavailable, or conflicts with the configured deployment")
	}
	root, currentPath, previousPath := binding.Root, path.Join(binding.Root, "current"), path.Join(binding.Root, "previous")
	selected := path.Join(root, "releases", releaseID)
	program := "set -eu; root=" + shellQuote(root) + "; target=" + shellQuote(selected) + "; current=" + shellQuote(currentPath) + "; trusted=" + shellQuote(expectedDigest) + "; " +
		"[ -d \"$root/releases\" ] && [ ! -L \"$root/releases\" ] && [ -d \"$target\" ] && [ ! -L \"$target\" ] || exit 2; " +
		"[ -f \"$target/.nexss-ops-release.sha256\" ] && [ ! -L \"$target/.nexss-ops-release.sha256\" ] || exit 2; " +
		"marker=$(cat -- \"$target/.nexss-ops-release.sha256\"); [ \"$marker\" = \"$trusted\" ] || exit 2; " +
		"[ -L \"$current\" ] || { [ ! -e \"$current\" ] && [ ! -L \"$current\" ]; }; " +
		"if [ -L \"$current\" ]; then current_target=$(readlink -- \"$current\"); case \"$current_target\" in /*) ;; *) current_target=\"$root/$current_target\" ;; esac; [ \"$current_target\" != \"$target\" ] || exit 3; fi"
	if err := driver.runRemoteScript(ctx, profile.SSH, program, nil, nil); err != nil {
		return fmt.Errorf("selected retained release is unavailable, unsafe, or does not match its local artifact")
	}
	if deployment.Runtime.PublicDirectory != "" {
		publicPath := path.Join(selected, deployment.Runtime.PublicDirectory)
		if err := driver.validateReleasePublicDirectory(ctx, profile.SSH, selected, publicPath); err != nil {
			return fmt.Errorf("selected release is missing its declared public directory")
		}
	}
	if current, err := driver.readlink(ctx, profile.SSH, currentPath); err != nil {
		return fmt.Errorf("inspect current code release pointer over strict-host SSH: %w", err)
	} else if current != "" && !pathWithinReleaseRoot(root, current) {
		return fmt.Errorf("current release pointer is outside the configured releases directory")
	}
	oldCurrent, err := driver.readlink(ctx, profile.SSH, currentPath)
	if err != nil {
		return fmt.Errorf("inspect current code release pointer over strict-host SSH: %w", err)
	}
	if hasConfiguredBackup(deployment) {
		backupID, err := driver.newReleaseID()
		if err != nil {
			return fmt.Errorf("create rollback backup identifier")
		}
		if err := driver.runConfiguredBackup(ctx, project, profile, binding, values, "rollback", backupID, currentPath); err != nil {
			return fmt.Errorf("pre-rollback backup failed; code was not changed")
		}
	}
	environmentBackup := ""
	if binding.EnvironmentFile != "" {
		rollbackID, err := driver.newReleaseID()
		if err != nil {
			return fmt.Errorf("create environment rollback identifier")
		}
		environmentBackup = binding.EnvironmentFile + ".ops-code-rollback-" + rollbackID
		if err := driver.applyReleaseEnvironment(ctx, profile.SSH, selected, binding.EnvironmentFile, environmentBackup, binding.EnvironmentFileMode, binding.EnvironmentFileGroup, rollbackID); err != nil {
			return fmt.Errorf("selected code release has no usable runtime environment revision; rollback was not activated; deploy that code with the updated OPS and selected target profile to record its environment")
		}
	}
	if err := driver.setCurrent(ctx, profile.SSH, currentPath, selected); err != nil {
		_, recoveryErr := driver.recoverRuntime(ctx, profile.SSH, deployment.Runtime, deployment.Health, binding, currentPath, oldCurrent, environmentBackup, environmentBackup != "")
		if recoveryErr != nil {
			return recoveryErr
		}
		return fmt.Errorf("activate selected code release")
	}
	if err := driver.ensurePublicRoot(ctx, profile.SSH, deployment.Runtime, binding); err != nil {
		_, recoveryErr := driver.recoverRuntime(ctx, profile.SSH, deployment.Runtime, deployment.Health, binding, currentPath, oldCurrent, environmentBackup, environmentBackup != "")
		if recoveryErr != nil {
			return recoveryErr
		}
		return fmt.Errorf("activate selected release public root")
	}
	err = driver.restartRuntime(ctx, profile.SSH, deployment.Runtime, binding.Service)
	if err == nil {
		err = driver.verifyRuntimeIdentity(ctx, profile.SSH, deployment.Runtime, binding.Service, selected, deployment.Artifact.ExecutableFiles)
	}
	if err == nil {
		err = driver.waitRuntimeHealth(ctx, profile.SSH, deployment.Health, binding.HealthBaseURL)
	}
	if err != nil {
		_, recoveryErr := driver.recoverRuntime(ctx, profile.SSH, deployment.Runtime, deployment.Health, binding, currentPath, oldCurrent, environmentBackup, environmentBackup != "")
		if recoveryErr != nil {
			return recoveryErr
		}
		return fmt.Errorf("selected rollback failed health verification or runtime identity check; previous code was restored: %w", err)
	}
	if environmentBackup != "" {
		if err := driver.removeRemote(ctx, profile.SSH, environmentBackup); err != nil {
			return AdapterError{Code: "cleanup_failed"}
		}
	}
	if oldCurrent != "" {
		if err := driver.setCurrent(ctx, profile.SSH, previousPath, oldCurrent); err != nil {
			return AdapterError{Code: "active_release_pointer_warning"}
		}
	}
	return nil
}

// RunActivateStaged chooses an integrity-verified staged upload and then uses the
// normal local-artifact, immutable-plan, confirmation, and target revalidation path.
func RunActivateStaged(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	inventory, ok := client.(StagedReleaseClient)
	if !ok {
		return fmt.Errorf("the selected adapter does not support staged release inventory")
	}
	records, err := inventory.ListStagedReleases(ctx, project)
	if err != nil {
		return fmt.Errorf("list staged releases: %w", err)
	}
	if len(records) == 0 {
		ui.Info("No complete staged OPS uploads are available.")
		return nil
	}
	options := make([]string, len(records))
	for i, record := range records {
		options[i] = fmt.Sprintf("%s — staged %s — %d bytes — sha256 %s", record.ID, time.Unix(record.StagedUnix, 0).UTC().Format(time.RFC3339), record.Size, record.SHA256)
	}
	choice, err := ui.Select("Choose a verified staged release to activate", options)
	if errors.Is(err, io.EOF) || choice == 0 && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read staged activation choice: %w", err)
	}
	if choice < 1 || choice > len(records) {
		return fmt.Errorf("setup UI returned an invalid staged activation choice")
	}
	return RunActivate(ctx, project, client, records[choice-1].ID, ui)
}

// RunRollbackToRelease selects from installed retained releases, never incoming staged uploads.
func RunRollbackToRelease(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	if err := validateRunInputs(project, client, ui); err != nil {
		return err
	}
	inventory, ok := client.(ReleaseManagementClient)
	if !ok {
		return fmt.Errorf("the selected adapter does not support installed release inventory")
	}
	rollback, ok := client.(SelectedReleaseRollbackClient)
	if !ok {
		return fmt.Errorf("the selected adapter does not support selected-release rollback")
	}
	releases, err := inventory.ListReleases(ctx, project)
	if err != nil {
		return fmt.Errorf("list installed releases: %w", err)
	}
	candidates := retainedRollbackCandidates(releases)
	if len(candidates) == 0 {
		ui.Info("No inactive retained OPS releases are available for rollback.")
		return nil
	}
	return SelectAndRollbackRetainedRelease(ctx, ui, candidates, rollback, project)
}

func retainedRollbackCandidates(releases []ReleaseRecord) []ReleaseRecord {
	candidates := make([]ReleaseRecord, 0, len(releases))
	seen := make(map[string]bool, len(releases))
	for _, release := range releases {
		if release.Active || !safeReleaseIDPattern.MatchString(release.ID) || seen[release.ID] {
			continue
		}
		seen[release.ID] = true
		candidates = append(candidates, release)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID > candidates[j].ID })
	return candidates
}

// SelectAndRollbackRetainedRelease confirms one inactive installed release before mutation.
func SelectAndRollbackRetainedRelease(ctx context.Context, ui SetupUI, records []ReleaseRecord, rollback SelectedReleaseRollbackClient, project ProjectContext) error {
	if ui == nil || rollback == nil {
		return fmt.Errorf("retained release selection requires a UI and rollback client")
	}
	candidates := retainedRollbackCandidates(records)
	if len(candidates) == 0 {
		ui.Info("No inactive retained OPS releases are available for rollback.")
		return nil
	}
	options := make([]string, len(candidates))
	for i, release := range candidates {
		status := "inactive"
		if release.Previous {
			status = "previous"
		}
		options[i] = release.ID + " — " + status
	}
	choice, err := ui.Select("Choose an installed retained release to roll back to", options)
	if errors.Is(err, io.EOF) || choice == 0 && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read retained release choice: %w", err)
	}
	if choice < 1 || choice > len(candidates) {
		return fmt.Errorf("setup UI returned an invalid retained release choice")
	}
	selected := candidates[choice-1]
	confirmed, err := ui.Confirm("Roll back code to installed release " + selected.ID + "? This does not restore a database or application data.")
	if errors.Is(err, io.EOF) || !confirmed && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read selected rollback confirmation: %w", err)
	}
	if err := rollback.RollbackRelease(ctx, project, selected.ID); err != nil {
		return fmt.Errorf("selected code rollback failed: %w", err)
	}
	ui.Success("Code rolled back to " + selected.ID + "; data was left unchanged.")
	return nil
}
