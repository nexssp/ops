package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
)

const retainedInactiveReleases = 3

func (client VPSAdapterClient) ListReleases(ctx context.Context, project ProjectContext) ([]ReleaseRecord, error) {
	if project.Manifest.OPS.Adapter != "vps" || project.Manifest.OPS.Deployment == nil {
		return nil, fmt.Errorf("release inventory requires a manifest using ops.adapter: vps")
	}
	_, profile, binding, err := (SharedVPSAdapter{
		ProfilesPath:         client.ProfilesPath,
		NewTargetSecretStore: client.NewTargetSecretStore,
		Driver:               client.Driver,
	}).target(project)
	if err != nil {
		return nil, err
	}
	return client.releaseDriver().ListReleases(ctx, profile.SSH, binding.Root)
}

func (client VPSAdapterClient) CleanupReleases(ctx context.Context, project ProjectContext, releaseIDs []string) error {
	if project.Manifest.OPS.Adapter != "vps" || project.Manifest.OPS.Deployment == nil {
		return fmt.Errorf("release cleanup requires a manifest using ops.adapter: vps")
	}
	if len(releaseIDs) == 0 {
		return fmt.Errorf("no inactive releases were selected for cleanup")
	}
	_, profile, binding, err := (SharedVPSAdapter{
		ProfilesPath:         client.ProfilesPath,
		NewTargetSecretStore: client.NewTargetSecretStore,
		Driver:               client.Driver,
	}).target(project)
	if err != nil {
		return err
	}
	return client.releaseDriver().CleanupReleases(ctx, profile.SSH, binding.Root, releaseIDs)
}

func (client VPSAdapterClient) releaseDriver() *VPSReleaseDriver {
	if client.Driver != nil {
		return client.Driver
	}
	return newDefaultVPSReleaseDriver()
}

func RunReleaseList(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	manager, ok := client.(ReleaseManagementClient)
	if !ok {
		return fmt.Errorf("the selected adapter does not support release inventory")
	}
	releases, err := manager.ListReleases(ctx, project)
	if err != nil {
		return fmt.Errorf("list code releases: %w", err)
	}
	if len(releases) == 0 {
		ui.Info("No OPS release directories were found.")
		return nil
	}
	for _, release := range releases {
		status := "inactive"
		if release.Active {
			status = "active"
		} else if release.Previous {
			status = "previous"
		}
		ui.Info(fmt.Sprintf("%s — %s", release.ID, status))
	}
	if staged, ok := client.(StagedReleaseClient); ok {
		incoming, err := staged.ListStagedReleases(ctx, project)
		if err != nil {
			return fmt.Errorf("list verified staged uploads: %w", err)
		}
		for _, release := range incoming {
			ui.Info(fmt.Sprintf("%s — staged — %d bytes — SHA256 %s", release.ID, release.Size, release.SHA256))
		}
	}
	return nil
}

func RunReleaseCleanup(ctx context.Context, project ProjectContext, client AdapterClient, ui SetupUI) error {
	manager, ok := client.(ReleaseManagementClient)
	if !ok {
		return fmt.Errorf("the selected adapter does not support release cleanup")
	}
	releases, err := manager.ListReleases(ctx, project)
	if err != nil {
		return fmt.Errorf("inspect code releases before cleanup: %w", err)
	}
	candidates := releaseCleanupCandidates(releases, retainedInactiveReleases)
	if len(candidates) == 0 {
		ui.Info("No inactive releases qualify for cleanup; active and previous releases are protected, and the three newest releases are retained.")
		return nil
	}
	ui.Warn("Exact inactive release directories proposed for deletion: " + strings.Join(candidates, ", "))
	ui.Info("Cleanup retains the active release, the previous release, and at least the three newest releases.")
	confirmed, err := ui.Confirm("Delete exactly the listed inactive release directories? The target will recheck active/previous pointers and protect the three newest releases before removing them.")
	if errors.Is(err, io.EOF) || !confirmed && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read release cleanup confirmation: %w", err)
	}
	if err := manager.CleanupReleases(ctx, project, candidates); err != nil {
		return fmt.Errorf("release cleanup failed: %w", err)
	}
	ui.Success(fmt.Sprintf("Removed %d inactive release(s).", len(candidates)))
	return nil
}

func releaseCleanupCandidates(releases []ReleaseRecord, retain int) []string {
	ordered := append([]ReleaseRecord(nil), releases...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].ModifiedAtUnix == ordered[j].ModifiedAtUnix {
			return ordered[i].ID > ordered[j].ID
		}
		return ordered[i].ModifiedAtUnix > ordered[j].ModifiedAtUnix
	})
	retained := 0
	candidates := make([]string, 0)
	for _, release := range ordered {
		if release.Active || release.Previous {
			continue
		}
		if retained < retain {
			retained++
			continue
		}
		candidates = append(candidates, release.ID)
	}
	return candidates
}

func releasePointerID(root, pointer string) (string, error) {
	if pointer == "" {
		return "", nil
	}
	if !path.IsAbs(pointer) || path.Clean(pointer) != pointer {
		return "", fmt.Errorf("release pointer is outside the configured releases directory")
	}
	if !pathWithinReleaseRoot(root, pointer) {
		if isReleaseDirectoryPointer(pointer) {
			return "", nil
		}
		return "", fmt.Errorf("release pointer is outside the configured releases directory")
	}
	id := path.Base(pointer)
	if !safeReleaseIDPattern.MatchString(id) || path.Join(root, "releases", id) != pointer {
		return "", fmt.Errorf("release pointer is not an OPS release directory")
	}
	return id, nil
}

func (driver *VPSReleaseDriver) ListReleases(ctx context.Context, sshConfig VPSSSHConfig, root string) ([]ReleaseRecord, error) {
	if !path.IsAbs(root) {
		return nil, fmt.Errorf("invalid remote release root")
	}
	releasesDir := path.Join(root, "releases")
	program := "set -eu; releases=" + shellQuote(releasesDir) + "; " +
		"if [ -L \"$releases\" ] || { [ -e \"$releases\" ] && [ ! -d \"$releases\" ]; }; then exit 2; fi; " +
		"if [ -d \"$releases\" ]; then for entry in \"$releases\"/*; do " +
		"[ -e \"$entry\" ] || [ -L \"$entry\" ] || continue; " +
		"[ -d \"$entry\" ] && [ ! -L \"$entry\" ] || continue; " +
		"id=$(basename -- \"$entry\"); modified=$(stat -c '%Y' -- \"$entry\") || exit 2; " +
		"printf '%s\\t%s\\n' \"$id\" \"$modified\"; done; fi"
	output, err := driver.ssh(ctx, sshConfig, program, nil, nil, true)
	if err != nil {
		return nil, fmt.Errorf("read remote release inventory over strict-host SSH (check target reachability, host-key trust, and release-directory access): %w", err)
	}
	current, err := driver.readlink(ctx, sshConfig, path.Join(root, "current"))
	if err != nil {
		return nil, fmt.Errorf("inspect current release pointer over strict-host SSH: %w", err)
	}
	previous, err := driver.readlink(ctx, sshConfig, path.Join(root, "previous"))
	if err != nil {
		return nil, fmt.Errorf("inspect previous release pointer over strict-host SSH: %w", err)
	}
	currentID, err := releasePointerID(root, current)
	if err != nil {
		return nil, err
	}
	previousID, err := releasePointerID(root, previous)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	seen := make(map[string]struct{}, len(lines))
	releases := make([]ReleaseRecord, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("release inventory contains an invalid directory timestamp")
		}
		id := fields[0]
		if !safeReleaseIDPattern.MatchString(id) {
			return nil, fmt.Errorf("release inventory contains a directory not managed by OPS")
		}
		modifiedAtUnix, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("release inventory contains an invalid directory timestamp")
		}
		if _, duplicate := seen[id]; duplicate {
			return nil, fmt.Errorf("release inventory contains a duplicate release ID")
		}
		seen[id] = struct{}{}
		releases = append(releases, ReleaseRecord{ID: id, ModifiedAtUnix: modifiedAtUnix, Active: id == currentID, Previous: id == previousID})
	}
	if currentID != "" {
		if _, exists := seen[currentID]; !exists {
			return nil, fmt.Errorf("active release pointer has no matching release directory")
		}
	}
	if previousID != "" {
		if _, exists := seen[previousID]; !exists {
			return nil, fmt.Errorf("previous release pointer has no matching release directory")
		}
	}
	sort.Slice(releases, func(i, j int) bool {
		if releases[i].ModifiedAtUnix == releases[j].ModifiedAtUnix {
			return releases[i].ID > releases[j].ID
		}
		return releases[i].ModifiedAtUnix > releases[j].ModifiedAtUnix
	})
	return releases, nil
}

func (driver *VPSReleaseDriver) CleanupReleases(ctx context.Context, sshConfig VPSSSHConfig, root string, releaseIDs []string) error {
	if !path.IsAbs(root) || len(releaseIDs) == 0 || len(releaseIDs) > 1000 {
		return fmt.Errorf("invalid release cleanup request")
	}
	releasesDir := path.Join(root, "releases")
	currentPath, previousPath := path.Join(root, "current"), path.Join(root, "previous")
	program := "set -eu; umask 077; releases=" + shellQuote(releasesDir) + "; current_path=" + shellQuote(currentPath) + "; previous_path=" + shellQuote(previousPath) + "; " +
		"if [ -L \"$releases\" ] || { [ -e \"$releases\" ] && [ ! -d \"$releases\" ]; }; then exit 2; fi; " +
		"if [ -e \"$current_path\" ] && [ ! -L \"$current_path\" ]; then exit 2; fi; " +
		"if [ -e \"$previous_path\" ] && [ ! -L \"$previous_path\" ]; then exit 2; fi; " +
		`inventory_file=$(mktemp); sorted_file=$inventory_file.sorted; protected_file=$inventory_file.protected; candidates_file=$(mktemp); trap 'rm -f -- "$inventory_file" "$sorted_file" "$protected_file" "$candidates_file"' EXIT
cat > "$candidates_file"
refresh_protected() {
  : > "$inventory_file"
  if [ -d "$releases" ]; then
    for entry in "$releases"/*; do
      [ -e "$entry" ] || [ -L "$entry" ] || continue
      [ -d "$entry" ] && [ ! -L "$entry" ] || continue
      id=${entry##*/}; case "$id" in *[!A-Za-z0-9_-]*|'') continue ;; esac
      case "${#id}" in 25|40|64) ;; *) continue ;; esac
      modified=$(stat -c '%Y' -- "$entry") || exit 2
      case "$modified" in ''|*[!0-9]*) exit 2 ;; esac
      printf '%s\t%s\n' "$modified" "$id" >> "$inventory_file"
    done
  fi
  sort -k1,1nr -k2,2r "$inventory_file" > "$sorted_file" || exit 2
  awk 'NR <= 3 {print $2}' "$sorted_file" > "$protected_file" || exit 2
}
check_candidate() {
  candidate_id=$1; current=; previous=
  if [ -L "$current_path" ]; then current=$(readlink -m -- "$current_path"); fi
  if [ -L "$previous_path" ]; then previous=$(readlink -m -- "$previous_path"); fi
  refresh_protected
  while IFS= read -r protected_id; do [ "$protected_id" != "$candidate_id" ] || exit 3; done < "$protected_file"
  target="$releases/$candidate_id"
  resolved_target=$(readlink -m -- "$target") || exit 2
  [ "$current" != "$resolved_target" ] && [ "$previous" != "$resolved_target" ] || exit 2
  [ -d "$target" ] && [ ! -L "$target" ] || exit 2
}
`
	seen := make(map[string]struct{}, len(releaseIDs))
	for _, id := range releaseIDs {
		if !safeReleaseIDPattern.MatchString(id) {
			return fmt.Errorf("release cleanup contains an invalid release ID")
		}
		if _, duplicate := seen[id]; duplicate {
			return fmt.Errorf("release cleanup contains a duplicate release ID")
		}
		seen[id] = struct{}{}
	}
	program += `validate_candidate_id() {
  case "$candidate_id" in *[!A-Za-z0-9_-]*|'') exit 2 ;; esac
  case "${#candidate_id}" in 25|40|64) ;; *) exit 2 ;; esac
}
while IFS= read -r candidate_id; do
  validate_candidate_id
  check_candidate "$candidate_id"
done < "$candidates_file"
while IFS= read -r candidate_id; do
  validate_candidate_id
  check_candidate "$candidate_id"
  target="$releases/$candidate_id"
  rm -rf -- "$target"
done < "$candidates_file"
`
	payload := []byte(strings.Join(releaseIDs, "\n") + "\n")
	defer clear(payload)
	return driver.runRemoteScript(ctx, sshConfig, program, nil, payload)
}
