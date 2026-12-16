package project

import (
	"context"
	"fmt"
	"path"
)

const releaseEnvironmentSnapshotName = ".nexss-ops-environment.snapshot"

// saveReleaseEnvironmentSnapshot binds the selected runtime environment to one
// immutable code release. A nil contents slice captures the target's current
// environment file; a non-nil slice stores those exact bytes without writing
// them to a controller-side file.
func (driver *VPSReleaseDriver) saveReleaseEnvironmentSnapshot(ctx context.Context, sshConfig VPSSSHConfig, releasePath, environmentPath string, contents []byte) error {
	if !path.IsAbs(releasePath) || !path.IsAbs(environmentPath) || releasePath == "/" || environmentPath == "/" {
		return fmt.Errorf("invalid runtime environment revision path")
	}
	snapshot := path.Join(releasePath, releaseEnvironmentSnapshotName)
	temporary := snapshot + ".ops-new"
	var program string
	if contents != nil {
		program = "set -eu; umask 077; release=" + shellQuote(releasePath) + "; snapshot=" + shellQuote(snapshot) + "; temporary=" + shellQuote(temporary) + "; " +
			"[ -d \"$release\" ] && [ ! -L \"$release\" ]; " +
			"if [ -L \"$snapshot\" ] || { [ -e \"$snapshot\" ] && [ ! -f \"$snapshot\" ]; } || [ -e \"$temporary\" ] || [ -L \"$temporary\" ]; then exit 2; fi; " +
			"trap 'rm -f -- \"$temporary\"' EXIT; printf '%s\\n' 'NEXSS_OPS_ENVIRONMENT_V1 present' > \"$temporary\"; cat >> \"$temporary\"; chmod 0600 -- \"$temporary\"; mv -fT -- \"$temporary\" \"$snapshot\"; trap - EXIT"
	} else {
		program = "set -eu; umask 077; release=" + shellQuote(releasePath) + "; source=" + shellQuote(environmentPath) + "; snapshot=" + shellQuote(snapshot) + "; temporary=" + shellQuote(temporary) + "; " +
			"[ -d \"$release\" ] && [ ! -L \"$release\" ]; " +
			"if [ -L \"$snapshot\" ] || { [ -e \"$snapshot\" ] && [ ! -f \"$snapshot\" ]; } || [ -e \"$temporary\" ] || [ -L \"$temporary\" ]; then exit 2; fi; trap 'rm -f -- \"$temporary\"' EXIT; " +
			"if [ -f \"$source\" ] && [ ! -L \"$source\" ]; then printf '%s\\n' 'NEXSS_OPS_ENVIRONMENT_V1 present' > \"$temporary\"; cat -- \"$source\" >> \"$temporary\"; " +
			"elif [ ! -e \"$source\" ] && [ ! -L \"$source\" ]; then printf '%s\\n' 'NEXSS_OPS_ENVIRONMENT_V1 absent' > \"$temporary\"; " +
			"else exit 2; fi; chmod 0600 -- \"$temporary\"; mv -fT -- \"$temporary\" \"$snapshot\"; trap - EXIT"
	}
	return driver.runRemoteScript(ctx, sshConfig, program, nil, contents)
}

// applyReleaseEnvironment stages a code release's runtime configuration at the
// external environment path and records the live file at backupPath for recovery.
func (driver *VPSReleaseDriver) applyReleaseEnvironment(ctx context.Context, sshConfig VPSSSHConfig, releasePath, environmentPath, backupPath, mode, group, identifier string) error {
	if !path.IsAbs(releasePath) || !path.IsAbs(environmentPath) || !path.IsAbs(backupPath) || !safeReleaseIDPattern.MatchString(identifier) {
		return fmt.Errorf("invalid runtime environment rollback request")
	}
	if mode == "" {
		mode = "0600"
	}
	if mode != "0600" && mode != "0640" {
		return fmt.Errorf("invalid runtime environment file mode")
	}
	snapshot := path.Join(releasePath, releaseEnvironmentSnapshotName)
	temporary := environmentPath + ".ops-code-new-" + identifier
	backupTemporary := backupPath + ".ops-new-" + identifier
	program := "set -eu; umask 077; release=" + shellQuote(releasePath) + "; snapshot=" + shellQuote(snapshot) + "; target=" + shellQuote(environmentPath) + "; backup=" + shellQuote(backupPath) + "; temporary=" + shellQuote(temporary) + "; backup_temporary=" + shellQuote(backupTemporary) + "; " +
		"[ -d \"$release\" ] && [ ! -L \"$release\" ] && [ -f \"$snapshot\" ] && [ ! -L \"$snapshot\" ] || exit 2; " +
		"if [ -L \"$target\" ] || { [ -e \"$target\" ] && [ ! -f \"$target\" ]; } || [ -e \"$backup\" ] || [ -L \"$backup\" ] || [ -e \"$temporary\" ] || [ -L \"$temporary\" ] || [ -e \"$backup_temporary\" ] || [ -L \"$backup_temporary\" ]; then exit 2; fi; " +
		"mkdir -p -- " + shellQuote(path.Dir(environmentPath)) + "; state=$(head -n 1 -- \"$snapshot\"); case \"$state\" in " +
		"'NEXSS_OPS_ENVIRONMENT_V1 present') tail -n +2 -- \"$snapshot\" > \"$temporary\"; chmod " + mode + " -- \"$temporary\" ;; " +
		"'NEXSS_OPS_ENVIRONMENT_V1 absent') ;; *) exit 2 ;; esac; "
	if group != "" {
		program += "if [ \"$state\" = 'NEXSS_OPS_ENVIRONMENT_V1 present' ]; then chgrp -- " + shellQuote(group) + " \"$temporary\"; fi; "
	}
	program += "cleanup() { status=$?; rm -f -- \"$temporary\" \"$backup_temporary\"; if [ \"$status\" -ne 0 ] && [ -f \"$backup\" ] && [ ! -L \"$backup\" ]; then mv -fT -- \"$backup\" \"$target\" || :; fi; exit \"$status\"; }; trap cleanup EXIT; " +
		"if [ -f \"$target\" ]; then cp -p -- \"$target\" \"$backup_temporary\"; mv -fT -- \"$backup_temporary\" \"$backup\"; else rm -f -- \"$backup\"; fi; " +
		"if [ \"$state\" = 'NEXSS_OPS_ENVIRONMENT_V1 present' ]; then mv -fT -- \"$temporary\" \"$target\"; else rm -f -- \"$target\"; fi; trap - EXIT"
	return driver.runRemoteScript(ctx, sshConfig, program, nil, nil)
}

func (driver *VPSReleaseDriver) syncCurrentEnvironmentRevision(ctx context.Context, sshConfig VPSSSHConfig, binding VPSProjectTarget) (string, error) {
	currentPath := path.Join(binding.Root, "current")
	releasePath, err := driver.readlink(ctx, sshConfig, currentPath)
	if err != nil {
		return "", fmt.Errorf("inspect current code release pointer over strict-host SSH: %w", err)
	}
	if releasePath == "" {
		return "", nil
	}
	if !pathWithinReleaseRoot(binding.Root, releasePath) {
		return "", fmt.Errorf("current release pointer is outside the configured releases directory")
	}
	return releasePath, nil
}
