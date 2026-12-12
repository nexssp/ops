package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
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
	return &VPSReleaseDriver{}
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
		ui.Info("No inactive releases qualify for cleanup; active and previous releases are protected, and at least three other releases are retained.")
		return nil
	}
	ui.Warn("Exact inactive release directories proposed for deletion: " + strings.Join(candidates, ", "))
	ui.Info("Cleanup retains the active release, the previous release, and the three newest other releases.")
	confirmed, err := ui.Confirm("Delete exactly the listed inactive release directories? The target will recheck active/previous pointers before removing them.")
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
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID > ordered[j].ID })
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
	if !path.IsAbs(pointer) || !pathWithinReleaseRoot(root, pointer) {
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
		"[ -d \"$entry\" ] && [ ! -L \"$entry\" ] || continue; basename -- \"$entry\"; done; fi"
	output, err := driver.ssh(ctx, sshConfig, program, nil, nil, true)
	if err != nil {
		return nil, fmt.Errorf("read remote release inventory")
	}
	current, err := driver.readlink(ctx, sshConfig, path.Join(root, "current"))
	if err != nil {
		return nil, fmt.Errorf("inspect current release pointer")
	}
	previous, err := driver.readlink(ctx, sshConfig, path.Join(root, "previous"))
	if err != nil {
		return nil, fmt.Errorf("inspect previous release pointer")
	}
	currentID, err := releasePointerID(root, current)
	if err != nil {
		return nil, err
	}
	previousID, err := releasePointerID(root, previous)
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(output))
	seen := make(map[string]struct{}, len(ids))
	releases := make([]ReleaseRecord, 0, len(ids))
	for _, id := range ids {
		if !safeReleaseIDPattern.MatchString(id) {
			return nil, fmt.Errorf("release inventory contains a directory not managed by OPS")
		}
		if _, duplicate := seen[id]; duplicate {
			return nil, fmt.Errorf("release inventory contains a duplicate release ID")
		}
		seen[id] = struct{}{}
		releases = append(releases, ReleaseRecord{ID: id, Active: id == currentID, Previous: id == previousID})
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
	sort.Slice(releases, func(i, j int) bool { return releases[i].ID > releases[j].ID })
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
		"current=; previous=; if [ -L \"$current_path\" ]; then current=$(readlink -- \"$current_path\"); fi; if [ -L \"$previous_path\" ]; then previous=$(readlink -- \"$previous_path\"); fi; "
	paths := make([]string, 0, len(releaseIDs))
	seen := make(map[string]struct{}, len(releaseIDs))
	for _, id := range releaseIDs {
		if !safeReleaseIDPattern.MatchString(id) {
			return fmt.Errorf("release cleanup contains an invalid release ID")
		}
		if _, duplicate := seen[id]; duplicate {
			return fmt.Errorf("release cleanup contains a duplicate release ID")
		}
		seen[id] = struct{}{}
		releasePath := path.Join(releasesDir, id)
		paths = append(paths, releasePath)
		quoted := shellQuote(releasePath)
		program += "target=" + quoted + "; [ \"$current\" != \"$target\" ] && [ \"$previous\" != \"$target\" ] || exit 2; " +
			"if [ -e \"$target\" ] || [ -L \"$target\" ]; then [ -d \"$target\" ] && [ ! -L \"$target\" ] || exit 2; fi; "
	}
	for _, releasePath := range paths {
		quoted := shellQuote(releasePath)
		program += "target=" + quoted + "; if [ -d \"$target\" ]; then rm -rf -- \"$target\"; fi; "
	}
	return driver.runRemoteScript(ctx, sshConfig, program, nil, nil)
}
