package project

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	maxDeploymentArtifactBytes = 256 << 20
	maxDeploymentArtifactFiles = 100000
	maxCapturedSSHOutputBytes  = 1 << 20
	defaultSSHCommandTimeout   = 30 * time.Minute
)

const remoteEnvironmentBootstrap = `set -eu
while IFS= read -r entry; do
  [ -n "$entry" ] || break
  name=${entry%%=*}
  encoded=${entry#*=}
  case "$name" in
    [A-Za-z_]* ) ;;
    * ) exit 2 ;;
  esac
  value=$(printf '%s' "$encoded" | base64 -d) || exit 2
  export "$name=$value"
done
exec "$@"
`

const remotePostgresBackupScript = `set -eu
umask 077
backup_step=configuration_validation
temporary=
service_temporary=
trap 'status=$?; trap - EXIT; if [ "$status" -ne 0 ]; then printf "NEXSS_OPS_BACKUP_FAILURE: %s\n" "$backup_step" >&2; fi; if [ -n "$temporary" ]; then rm -rf -- "$temporary" >/dev/null 2>&1 || :; fi; if [ -n "$service_temporary" ]; then rm -rf -- "$service_temporary" >/dev/null 2>&1 || :; fi; exit "$status"' EXIT
: "${NEXSS_OPS_BACKUP_DIR:?}"
: "${NEXSS_OPS_BACKUP_NAME:?}"
: "${NEXSS_OPS_SERVER_MAJOR:?}"
backup_step=connection_configuration
service_temporary=$(mktemp -d /tmp/nexss-ops-db-XXXXXXXX)
chmod 0700 -- "$service_temporary"
cat > "$service_temporary/pg_service.conf"
[ -s "$service_temporary/pg_service.conf" ]
chmod 0600 -- "$service_temporary/pg_service.conf"
export PGSERVICEFILE="$service_temporary/pg_service.conf"
unset NEXSS_OPS_DATABASE_URL PGDATABASE PGSERVICE
database_service=service=` + postgresBackupServiceName + `
backup_step=backup_name_validation
case "$NEXSS_OPS_BACKUP_NAME" in *[!A-Za-z0-9._-]*|'') exit 2 ;; esac
backup_step=backup_directory_validation
case "$NEXSS_OPS_BACKUP_DIR" in /*) ;; *) exit 2 ;; esac
backup_step=backup_directory_preparation
mkdir -p -- "$NEXSS_OPS_BACKUP_DIR"
[ -d "$NEXSS_OPS_BACKUP_DIR" ] && [ ! -L "$NEXSS_OPS_BACKUP_DIR" ]
chmod 0700 -- "$NEXSS_OPS_BACKUP_DIR"
backup_step=server_version_query
server_version_num=$(psql --dbname="$database_service" --no-psqlrc --tuples-only --no-align --set=ON_ERROR_STOP=1 --command='SHOW server_version_num')
backup_step=server_version_validation
case "$server_version_num" in ''|*[!0-9]*) exit 2 ;; esac
server_major=$((server_version_num / 10000))
backup_step=client_version_query
client_version=$(pg_dump --version)
backup_step=client_version_validation
client_major=${client_version##* }
client_major=${client_major%%.*}
case "$client_major" in ''|*[!0-9]*) exit 2 ;; esac
backup_step=version_compatibility_check
[ "$client_major" -ge "$server_major" ]
if [ "$NEXSS_OPS_SERVER_MAJOR" -gt 0 ]; then
  [ "$server_major" -eq "$NEXSS_OPS_SERVER_MAJOR" ]
fi
backup_step=snapshot_creation
temporary=$(mktemp -d "$NEXSS_OPS_BACKUP_DIR/.nexss-ops-XXXXXXXX")
pg_dump --dbname="$database_service" --format=custom --no-owner --no-privileges --file="$temporary/database.dump"
backup_step=snapshot_verification
pg_restore --list "$temporary/database.dump" >/dev/null
rm -rf -- "$service_temporary"
service_temporary=
unset PGSERVICEFILE
(cd -- "$temporary" && sha256sum database.dump > SHA256SUMS)
printf 'postgres_server_major=%s\n' "$server_major" > "$temporary/metadata.txt"
chmod 0600 -- "$temporary/database.dump" "$temporary/SHA256SUMS" "$temporary/metadata.txt"
backup_step=backup_publication
backup_destination="$NEXSS_OPS_BACKUP_DIR/$NEXSS_OPS_BACKUP_NAME"
if [ -e "$backup_destination" ] || [ -L "$backup_destination" ]; then
  backup_step=backup_destination_collision
  printf 'NEXSS_OPS_BACKUP_DESTINATION_COLLISION: name=%s\n' "$NEXSS_OPS_BACKUP_NAME" >&2
  exit 2
fi
if ! mv -Tn -- "$temporary" "$backup_destination"; then
  if [ -e "$temporary" ] && { [ -e "$backup_destination" ] || [ -L "$backup_destination" ]; }; then
    backup_step=backup_destination_collision
    printf 'NEXSS_OPS_BACKUP_DESTINATION_COLLISION: name=%s\n' "$NEXSS_OPS_BACKUP_NAME" >&2
  fi
  exit 2
fi
if [ -e "$temporary" ]; then
  backup_step=backup_destination_collision
  printf 'NEXSS_OPS_BACKUP_DESTINATION_COLLISION: name=%s\n' "$NEXSS_OPS_BACKUP_NAME" >&2
  exit 2
fi
temporary=
trap - EXIT
`

var safeReleaseIDPattern = regexp.MustCompile(`^(?:[0-9]{8}T[0-9]{6}Z-[a-z0-9]{8}|[0-9a-f]{40,64}|v(?:0|[1-9][0-9]{0,62})\.(?:0|[1-9][0-9]{0,62})\.(?:0|[1-9][0-9]{0,62}))$`)

// VPSReleaseDriver activates immutable code releases over strict-host-key SSH.
// Remote paths and service names come only from a validated private profile.
type VPSReleaseDriver struct {
	SSHPath                  string
	SSHCommandTimeout        time.Duration // <= 0 uses defaultSSHCommandTimeout
	sshConnectTimeoutSeconds int           // <= 0 uses 15
	HTTPClient               *http.Client
	Now                      func() time.Time
	PollInterval             time.Duration
	HealthAttempts           int
	operationLogs            *OperationLogStore
	operationLogInitErr      error
}

func (driver *VPSReleaseDriver) Deploy(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, values, buildValues map[string]string) error {
	releaseID, err := driver.Build(ctx, project, buildValues)
	if err != nil {
		return err
	}
	if err := driver.Upload(ctx, project, profile, binding, releaseID); err != nil {
		return err
	}
	return driver.Activate(ctx, project, profile, binding, values, releaseID)
}

func (driver *VPSReleaseDriver) Backup(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, values map[string]string) error {
	if project.Manifest.OPS.Deployment == nil {
		return fmt.Errorf("deployment manifest is missing")
	}
	backupID, err := driver.newReleaseID()
	if err != nil {
		return fmt.Errorf("create backup identifier: %w", err)
	}
	return driver.runConfiguredBackup(ctx, project, profile, binding, values, "manual", backupID, path.Join(binding.Root, "current"))
}

// UpdateEnvironment changes the external runtime file only; it does not build,
// upload, or switch a code release and does not run a database backup.
func (driver *VPSReleaseDriver) UpdateEnvironment(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, values map[string]string) error {
	deployment := project.Manifest.OPS.Deployment
	if deployment == nil || binding.EnvironmentFile == "" {
		return fmt.Errorf("an external runtime environment file is not configured")
	}
	if deployment.Runtime.Kind == "systemd" && deployment.Runtime.SystemdScope == "user" {
		if err := driver.checkUserService(ctx, profile.SSH, effectiveRuntimeServiceName(deployment.Runtime, binding.Service)); err != nil {
			return fmt.Errorf("site-user systemd manager or service is unavailable: %w", err)
		}
	}
	if len(values) == 0 {
		return fmt.Errorf("no runtime environment values are configured; the existing file was left unchanged")
	}
	releasePath, err := driver.syncCurrentEnvironmentRevision(ctx, profile.SSH, binding)
	if err != nil {
		return err
	}
	contents, err := environmentFile(values)
	if err != nil {
		return err
	}
	defer clear(contents)
	id, err := driver.newReleaseID()
	if err != nil {
		return fmt.Errorf("create environment update identifier: %w", err)
	}
	previous := binding.EnvironmentFile + ".ops-previous"
	temporary := binding.EnvironmentFile + ".ops-update-" + id
	backupTemporary := binding.EnvironmentFile + ".ops-previous-new-" + id
	if err := driver.installEnvironmentUpdate(ctx, profile.SSH, binding.EnvironmentFile, previous, temporary, backupTemporary, binding.EnvironmentFileMode, binding.EnvironmentFileGroup, contents); err != nil {
		return fmt.Errorf("install external runtime environment update: %w", err)
	}
	if err = driver.restartRuntime(ctx, profile.SSH, deployment.Runtime, binding.Service); err == nil {
		err = driver.waitRuntimeHealth(ctx, profile.SSH, deployment.Health, binding.HealthBaseURL)
	}
	if err != nil {
		failure := fmt.Errorf("environment update failed health verification: %w", err)
		var recoveryFailures []error
		if restoreErr := driver.restoreEnvironment(ctx, profile.SSH, binding.EnvironmentFile, previous); restoreErr != nil {
			recoveryFailures = append(recoveryFailures, fmt.Errorf("restore previous runtime environment: %w", restoreErr))
		}
		if restoreErr := driver.restartRuntime(ctx, profile.SSH, deployment.Runtime, binding.Service); restoreErr != nil {
			recoveryFailures = append(recoveryFailures, fmt.Errorf("restart project service after environment restore: %w", restoreErr))
		}
		if restoreErr := driver.waitRuntimeHealth(ctx, profile.SSH, deployment.Health, binding.HealthBaseURL); restoreErr != nil {
			recoveryFailures = append(recoveryFailures, fmt.Errorf("verify health after environment restore: %w", restoreErr))
		}
		if len(recoveryFailures) > 0 {
			return errors.Join(failure, recoveryFailedWithCauses(recoveryFailures...))
		}
		return fmt.Errorf("%w; previous environment was restored", failure)
	}
	if releasePath != "" {
		if err := driver.saveReleaseEnvironmentSnapshot(ctx, profile.SSH, releasePath, binding.EnvironmentFile, contents); err != nil {
			failure := fmt.Errorf("save runtime environment revision for the active code release: %w", err)
			var recoveryFailures []error
			if restoreErr := driver.restoreEnvironment(ctx, profile.SSH, binding.EnvironmentFile, previous); restoreErr != nil {
				recoveryFailures = append(recoveryFailures, fmt.Errorf("restore previous runtime environment: %w", restoreErr))
			}
			if restoreErr := driver.restartRuntime(ctx, profile.SSH, deployment.Runtime, binding.Service); restoreErr != nil {
				recoveryFailures = append(recoveryFailures, fmt.Errorf("restart project service after environment restore: %w", restoreErr))
			}
			if restoreErr := driver.waitRuntimeHealth(ctx, profile.SSH, deployment.Health, binding.HealthBaseURL); restoreErr != nil {
				recoveryFailures = append(recoveryFailures, fmt.Errorf("verify health after environment restore: %w", restoreErr))
			}
			if len(recoveryFailures) > 0 {
				return errors.Join(failure, recoveryFailedWithCauses(recoveryFailures...))
			}
			return fmt.Errorf("%w; previous environment was restored", failure)
		}
	}
	return nil
}

// UndoEnvironment restores the last environment-only change and consumes the
// one-step undo point only after runtime health succeeds. Code is untouched.
func (driver *VPSReleaseDriver) UndoEnvironment(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget) error {
	deployment := project.Manifest.OPS.Deployment
	if deployment == nil || binding.EnvironmentFile == "" {
		return fmt.Errorf("an external runtime environment file is not configured")
	}
	if deployment.Runtime.Kind == "systemd" && deployment.Runtime.SystemdScope == "user" {
		if err := driver.checkUserService(ctx, profile.SSH, effectiveRuntimeServiceName(deployment.Runtime, binding.Service)); err != nil {
			return fmt.Errorf("site-user systemd manager or service is unavailable: %w", err)
		}
	}
	releasePath, err := driver.syncCurrentEnvironmentRevision(ctx, profile.SSH, binding)
	if err != nil {
		return err
	}
	id, err := driver.newReleaseID()
	if err != nil {
		return fmt.Errorf("create environment undo identifier: %w", err)
	}
	previous := binding.EnvironmentFile + ".ops-previous"
	currentBackup := binding.EnvironmentFile + ".ops-undo-current-" + id
	restoredTemporary := binding.EnvironmentFile + ".ops-undo-new-" + id
	if err := driver.stageEnvironmentUndo(ctx, profile.SSH, binding.EnvironmentFile, previous, currentBackup, restoredTemporary); err != nil {
		return fmt.Errorf("previous environment snapshot is unavailable or unsafe: %w", err)
	}
	if err = driver.restartRuntime(ctx, profile.SSH, deployment.Runtime, binding.Service); err == nil {
		err = driver.waitRuntimeHealth(ctx, profile.SSH, deployment.Health, binding.HealthBaseURL)
	}
	if err != nil {
		failure := fmt.Errorf("environment undo failed health verification: %w", err)
		var recoveryFailures []error
		if restoreErr := driver.restoreEnvironment(ctx, profile.SSH, binding.EnvironmentFile, currentBackup); restoreErr != nil {
			recoveryFailures = append(recoveryFailures, fmt.Errorf("restore current runtime environment: %w", restoreErr))
		}
		if restoreErr := driver.restartRuntime(ctx, profile.SSH, deployment.Runtime, binding.Service); restoreErr != nil {
			recoveryFailures = append(recoveryFailures, fmt.Errorf("restart project service after environment restore: %w", restoreErr))
		}
		if restoreErr := driver.waitRuntimeHealth(ctx, profile.SSH, deployment.Health, binding.HealthBaseURL); restoreErr != nil {
			recoveryFailures = append(recoveryFailures, fmt.Errorf("verify health after environment restore: %w", restoreErr))
		}
		if cleanupErr := driver.removeRemote(ctx, profile.SSH, currentBackup); cleanupErr != nil {
			recoveryFailures = append(recoveryFailures, fmt.Errorf("remove current environment backup: %w", cleanupErr))
		}
		if len(recoveryFailures) > 0 {
			return errors.Join(failure, recoveryFailedWithCauses(recoveryFailures...))
		}
		return fmt.Errorf("%w; current environment was restored", failure)
	}
	if releasePath != "" {
		if err := driver.saveReleaseEnvironmentSnapshot(ctx, profile.SSH, releasePath, binding.EnvironmentFile, nil); err != nil {
			failure := fmt.Errorf("save runtime environment revision for the active code release: %w", err)
			var recoveryFailures []error
			if restoreErr := driver.restoreEnvironment(ctx, profile.SSH, binding.EnvironmentFile, currentBackup); restoreErr != nil {
				recoveryFailures = append(recoveryFailures, fmt.Errorf("restore current runtime environment: %w", restoreErr))
			}
			if restoreErr := driver.restartRuntime(ctx, profile.SSH, deployment.Runtime, binding.Service); restoreErr != nil {
				recoveryFailures = append(recoveryFailures, fmt.Errorf("restart project service after environment restore: %w", restoreErr))
			}
			if restoreErr := driver.waitRuntimeHealth(ctx, profile.SSH, deployment.Health, binding.HealthBaseURL); restoreErr != nil {
				recoveryFailures = append(recoveryFailures, fmt.Errorf("verify health after environment restore: %w", restoreErr))
			}
			if cleanupErr := driver.removeRemote(ctx, profile.SSH, currentBackup); cleanupErr != nil {
				recoveryFailures = append(recoveryFailures, fmt.Errorf("remove current environment backup: %w", cleanupErr))
			}
			if len(recoveryFailures) > 0 {
				return errors.Join(failure, recoveryFailedWithCauses(recoveryFailures...))
			}
			return fmt.Errorf("%w; current environment was restored", failure)
		}
	}
	if err := driver.removeRemote(ctx, profile.SSH, previous); err != nil {
		return errors.Join(AdapterError{Code: "cleanup_failed"}, fmt.Errorf("remove consumed previous environment snapshot: %w", err))
	}
	if err := driver.removeRemote(ctx, profile.SSH, currentBackup); err != nil {
		return errors.Join(AdapterError{Code: "cleanup_failed"}, fmt.Errorf("remove current environment backup: %w", err))
	}
	return nil
}

func (driver *VPSReleaseDriver) installEnvironmentUpdate(ctx context.Context, sshConfig VPSSSHConfig, targetPath, previousPath, temporaryPath, backupTemporaryPath, mode, group string, contents []byte) error {
	if len(contents) == 0 {
		return fmt.Errorf("runtime environment file must contain at least one value")
	}
	if mode == "" {
		mode = "0600"
	}
	program := "set -eu; umask 077; mkdir -p -- " + shellQuote(path.Dir(targetPath)) + "; " +
		"if [ -L " + shellQuote(targetPath) + " ] || [ ! -f " + shellQuote(targetPath) + " ]; then exit 2; fi; " +
		"if [ -L " + shellQuote(previousPath) + " ] || { [ -e " + shellQuote(previousPath) + " ] && [ ! -f " + shellQuote(previousPath) + " ]; }; then exit 2; fi; " +
		"if [ -e " + shellQuote(temporaryPath) + " ] || [ -L " + shellQuote(temporaryPath) + " ] || [ -e " + shellQuote(backupTemporaryPath) + " ] || [ -L " + shellQuote(backupTemporaryPath) + " ]; then exit 2; fi; " +
		"trap " + shellQuote("rm -f -- "+shellQuote(temporaryPath)+" "+shellQuote(backupTemporaryPath)) + " 0; " +
		"cat > " + shellQuote(temporaryPath) + "; chmod " + mode + " " + shellQuote(temporaryPath) + "; "
	if group != "" {
		program += "chgrp -- " + shellQuote(group) + " " + shellQuote(temporaryPath) + "; "
	}
	program += "cp -p -- " + shellQuote(targetPath) + " " + shellQuote(backupTemporaryPath) + "; " +
		"mv -f -- " + shellQuote(backupTemporaryPath) + " " + shellQuote(previousPath) + "; " +
		"mv -f -- " + shellQuote(temporaryPath) + " " + shellQuote(targetPath)
	return driver.runRemoteScript(ctx, sshConfig, program, nil, contents)
}

func (driver *VPSReleaseDriver) stageEnvironmentUndo(ctx context.Context, sshConfig VPSSSHConfig, targetPath, previousPath, currentBackupPath, restoredTemporaryPath string) error {
	program := "set -eu; umask 077; " +
		"if [ -L " + shellQuote(targetPath) + " ] || [ ! -f " + shellQuote(targetPath) + " ]; then exit 2; fi; " +
		"if [ -L " + shellQuote(previousPath) + " ] || [ ! -f " + shellQuote(previousPath) + " ]; then exit 2; fi; " +
		"if [ -e " + shellQuote(currentBackupPath) + " ] || [ -L " + shellQuote(currentBackupPath) + " ] || [ -e " + shellQuote(restoredTemporaryPath) + " ] || [ -L " + shellQuote(restoredTemporaryPath) + " ]; then exit 2; fi; " +
		"trap " + shellQuote("rm -f -- "+shellQuote(currentBackupPath)+" "+shellQuote(restoredTemporaryPath)) + " 0; " +
		"cp -p -- " + shellQuote(targetPath) + " " + shellQuote(currentBackupPath) + "; " +
		"cp -p -- " + shellQuote(previousPath) + " " + shellQuote(restoredTemporaryPath) + "; " +
		"mv -f -- " + shellQuote(restoredTemporaryPath) + " " + shellQuote(targetPath) + "; trap - 0"
	return driver.runRemoteScript(ctx, sshConfig, program, nil, nil)
}

func (driver *VPSReleaseDriver) runConfiguredBackup(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, values map[string]string, action, identifier, workingDirectory string) (backupErr error) {
	defer func() {
		if backupErr != nil {
			backupErr = configuredBackupFailure(backupErr)
		}
	}()

	deployment := project.Manifest.OPS.Deployment
	if deployment == nil {
		return fmt.Errorf("deployment manifest is missing")
	}
	operation := "configured backup"
	if action == "activate" {
		operation = "pre-activation backup"
	} else if action == "manual" {
		operation = "manual backup"
	} else if action == "rollback" {
		operation = "pre-rollback backup"
	}
	if policy := deployment.PostgresBackup; policy != nil {
		ctx = withOperationLogName(ctx, "PostgreSQL "+operation)
		databaseURL := values[policy.DatabaseEnv]
		if databaseURL == "" || binding.BackupRoot == "" {
			return fmt.Errorf("PostgreSQL backup settings are incomplete")
		}
		serviceFile, err := postgresBackupServiceFile(databaseURL)
		if err != nil {
			return err
		}
		defer clear(serviceFile)
		if !safeReleaseIDPattern.MatchString(identifier) {
			return fmt.Errorf("backup identifier is invalid")
		}
		backupAttemptID, err := driver.newReleaseID()
		if err != nil {
			return fmt.Errorf("create PostgreSQL backup attempt identifier: %w", err)
		}
		backupName := backupAttemptID
		program := "export NEXSS_OPS_BACKUP_NAME=" + shellQuote(backupName) + "\n" + remotePostgresBackupScript
		environment := map[string]string{
			"NEXSS_OPS_BACKUP_DIR":   binding.BackupRoot,
			"NEXSS_OPS_SERVER_MAJOR": fmt.Sprint(policy.ServerMajor),
		}
		redactions := postgresBackupServiceFileRedactions(serviceFile)
		if err := driver.runRemoteScriptWithInputRedactions(ctx, profile.SSH, program, environment, serviceFile, redactions); err != nil {
			return fmt.Errorf("verified PostgreSQL backup failed: %w", err)
		}
		return nil
	}
	if deployment.Hooks.Backup == nil {
		return fmt.Errorf("project backup hook is not configured")
	}
	ctx = withOperationLogName(ctx, operation+" hook")
	if !path.IsAbs(workingDirectory) {
		return fmt.Errorf("backup working directory is invalid")
	}
	workdir := workingDirectory
	if deployment.Hooks.Backup.Dir != "" {
		workdir = path.Join(workingDirectory, filepath.ToSlash(deployment.Hooks.Backup.Dir))
	}
	environment := cloneStringMap(values)
	if binding.BackupRoot != "" {
		environment["NEXSS_OPS_BACKUP_DIR"] = binding.BackupRoot
	}
	if err := driver.runRemoteCommand(ctx, profile.SSH, deployment.Hooks.Backup.Run, workdir, environment, nil); err != nil {
		return fmt.Errorf("project backup hook failed: %w", err)
	}
	return nil
}

func configuredBackupFailure(cause error) error {
	nextStep := sshRemoteCommandNextStep(cause)
	if nextStep == "" {
		nextStep = "Review the configured backup and target-profile settings, correct the reported issue, then retry."
	}
	return fmt.Errorf("configured backup failed: %w; Next: %s", cause, nextStep)
}

func (driver *VPSReleaseDriver) rollbackFailure(ctx context.Context, profile VPSProfile, deployment *DeploymentSpec, binding VPSProjectTarget, currentPath, current, environmentBackup, phase string, cause error) error {
	failure := fmt.Errorf("%s: %w", phase, cause)
	if _, recoveryErr := driver.recoverRuntime(ctx, profile.SSH, deployment.Runtime, deployment.Health, binding, currentPath, current, environmentBackup, environmentBackup != ""); recoveryErr != nil {
		return errors.Join(failure, fmt.Errorf("recover after failed code rollback: %w", recoveryErr))
	}
	return failure
}

func (driver *VPSReleaseDriver) Rollback(ctx context.Context, project ProjectContext, profile VPSProfile, binding VPSProjectTarget, values map[string]string) error {
	deployment := project.Manifest.OPS.Deployment
	if deployment == nil {
		return fmt.Errorf("deployment manifest is missing")
	}
	if deployment.Runtime.Kind == "systemd" && deployment.Runtime.SystemdScope == "user" {
		if err := driver.checkUserService(ctx, profile.SSH, effectiveRuntimeServiceName(deployment.Runtime, binding.Service)); err != nil {
			return fmt.Errorf("site-user systemd manager or service is unavailable: %w", err)
		}
	}
	root := binding.Root
	currentPath := path.Join(root, "current")
	previousPath := path.Join(root, "previous")
	current, err := driver.readlink(ctx, profile.SSH, currentPath)
	if err != nil {
		return fmt.Errorf("inspect current code release pointer over strict-host SSH: %w", err)
	}
	previous, err := driver.readlink(ctx, profile.SSH, previousPath)
	if err != nil {
		return fmt.Errorf("inspect previous code release pointer over strict-host SSH: %w", err)
	}
	if previous == "" || !pathWithinReleaseRoot(root, previous) {
		return fmt.Errorf("no valid previous code release is available")
	}
	if current != "" && !pathWithinReleaseRoot(root, current) {
		return fmt.Errorf("current release pointer is outside the configured releases directory")
	}
	if hasConfiguredBackup(deployment) {
		backupID, err := driver.newReleaseID()
		if err != nil {
			return fmt.Errorf("create rollback backup identifier: %w", err)
		}
		if err := driver.runConfiguredBackup(ctx, project, profile, binding, values, "rollback", backupID, currentPath); err != nil {
			return fmt.Errorf("pre-rollback backup failed; code was not changed: %w", err)
		}
	}
	environmentBackup := ""
	if binding.EnvironmentFile != "" {
		rollbackID, err := driver.newReleaseID()
		if err != nil {
			return fmt.Errorf("create environment rollback identifier: %w", err)
		}
		environmentBackup = binding.EnvironmentFile + ".ops-code-rollback-" + rollbackID
		if err := driver.applyReleaseEnvironment(ctx, profile.SSH, previous, binding.EnvironmentFile, environmentBackup, binding.EnvironmentFileMode, binding.EnvironmentFileGroup, rollbackID); err != nil {
			return fmt.Errorf("previous code release has no usable runtime environment revision; rollback was not activated; deploy that code with the updated OPS and selected target profile to record its environment: %w", err)
		}
	}
	if err := driver.setCurrent(ctx, profile.SSH, currentPath, previous); err != nil {
		return driver.rollbackFailure(ctx, profile, deployment, binding, currentPath, current, environmentBackup, "activate previous code release", err)
	}
	if err := driver.restartRuntime(ctx, profile.SSH, deployment.Runtime, binding.Service); err != nil {
		return driver.rollbackFailure(ctx, profile, deployment, binding, currentPath, current, environmentBackup, "restart project service after code rollback", err)
	}
	if err := driver.verifyRuntimeIdentity(ctx, profile.SSH, deployment.Runtime, binding.Service, previous, deployment.Artifact.ExecutableFiles); err != nil {
		return driver.rollbackFailure(ctx, profile, deployment, binding, currentPath, current, environmentBackup, "verify rolled-back runtime identity", err)
	}
	if err := driver.waitRuntimeHealth(ctx, profile.SSH, deployment.Health, binding.HealthBaseURL); err != nil {
		return driver.rollbackFailure(ctx, profile, deployment, binding, currentPath, current, environmentBackup, "project health check did not pass after code rollback", err)
	}
	if environmentBackup != "" {
		if err := driver.removeRemote(ctx, profile.SSH, environmentBackup); err != nil {
			return errors.Join(AdapterError{Code: "cleanup_failed"}, fmt.Errorf("remove rollback environment backup: %w", err))
		}
	}
	if current != "" {
		if err := driver.setCurrent(ctx, profile.SSH, previousPath, current); err != nil {
			return errors.Join(AdapterError{Code: "active_release_pointer_warning"}, fmt.Errorf("record previous code release pointer: %w", err))
		}
	}
	return nil
}

func (driver *VPSReleaseDriver) runBuild(ctx context.Context, project ProjectContext, commands []CommandSpec, environmentValues map[string]string) error {
	return driver.runBuildWithOutput(ctx, project, commands, environmentValues, os.Stdout, os.Stderr)
}

func (driver *VPSReleaseDriver) runBuildWithOutput(ctx context.Context, project ProjectContext, commands []CommandSpec, environmentValues map[string]string, stdout, stderr io.Writer) error {
	environment := buildEnvironment(environmentValues)
	for index, specification := range commands {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("build step %d/%d canceled: %w", index+1, len(commands), err)
		}
		command := exec.CommandContext(ctx, specification.Run[0], specification.Run[1:]...)
		command.Dir = project.Dir
		if specification.Dir != "" {
			resolved, err := safeProjectDirectory(project.Dir, specification.Dir)
			if err != nil {
				return fmt.Errorf("build step %d/%d working directory: %w", index+1, len(commands), err)
			}
			command.Dir = resolved
		}
		reportBuildProgress(ctx, fmt.Sprintf("Build step %d/%d: %s", index+1, len(commands), safeTerminalText(filepath.Base(specification.Run[0]))))
		logging := driver != nil && driver.operationLogs != nil
		var stdoutCapture, stderrCapture diagnosticCaptureBuffer
		if logging {
			stdoutCapture.limit = maxOperationLogCaptureBytes
			stderrCapture.limit = maxOperationLogCaptureBytes
			stdoutTarget, stderrTarget := stdout, stderr
			if stdoutTarget == nil {
				stdoutTarget = io.Discard
			}
			if stderrTarget == nil {
				stderrTarget = io.Discard
			}
			command.Stdout = io.MultiWriter(stdoutTarget, &stdoutCapture)
			command.Stderr = io.MultiWriter(stderrTarget, &stderrCapture)
		} else {
			command.Stdout = stdout
			command.Stderr = stderr
		}
		command.Env = environment
		if err := command.Run(); err != nil {
			failure := fmt.Errorf("build step %d/%d (%s) failed: %w", index+1, len(commands), safeTerminalText(filepath.Base(specification.Run[0])), err)
			if logging {
				redactions := append(environmentRedactionValues(environmentValues), project.Dir, command.Dir)
				entry := OperationLogEntry{
					Operation: fmt.Sprintf("%s step %d/%d", operationLogName(ctx, "local build"), index+1, len(commands)),
					Command:   formatCommandArguments(specification.Run, redactions),
					Error:     failure.Error(),
					Stdout:    string(stdoutCapture.data),
					Stderr:    string(stderrCapture.data),
					Truncated: stdoutCapture.truncated || stderrCapture.truncated,
				}
				failure = driver.persistOperationFailure(ctx, failure, entry, redactions)
			}
			clear(stdoutCapture.data)
			clear(stderrCapture.data)
			return failure
		}
		clear(stdoutCapture.data)
		clear(stderrCapture.data)
	}
	return nil
}

func buildEnvironment(values map[string]string) []string {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sortStrings(keys)
	result := make([]string, 0, len(os.Environ())+len(values))
	for _, entry := range os.Environ() {
		name, _, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		if _, overridden := values[name]; !overridden {
			result = append(result, entry)
		}
	}
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result
}

func safeProjectDirectory(projectDir, relative string) (string, error) {
	base, err := filepath.EvalSymlinks(projectDir)
	if err != nil {
		return "", fmt.Errorf("resolve project directory for build: %w", err)
	}
	requested := filepath.Join(base, filepath.FromSlash(relative))
	resolved, err := filepath.EvalSymlinks(requested)
	if err != nil {
		return "", fmt.Errorf("resolve declared build directory: %w", err)
	}
	rel, err := filepath.Rel(base, resolved)
	if err != nil {
		return "", fmt.Errorf("check declared build directory boundary: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("declared build directory escapes the project")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("inspect declared build directory: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("declared build directory must exist and be a directory")
	}
	return resolved, nil
}

func packageArtifact(projectDir string, spec ArtifactSpec) ([]byte, error) {
	root := filepath.Join(projectDir, filepath.FromSlash(spec.Path))
	info, err := os.Lstat(root)
	if err != nil {
		return nil, fmt.Errorf("inspect declared artifact path: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("declared artifact path is unavailable or is a symlink")
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("declared artifact path must be a directory")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve declared artifact path: %w", err)
	}
	base, err := filepath.EvalSymlinks(projectDir)
	if err != nil {
		return nil, fmt.Errorf("resolve project directory: %w", err)
	}
	relative, err := filepath.Rel(base, root)
	if err != nil {
		return nil, fmt.Errorf("check artifact path boundary: %w", err)
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("artifact path escapes project directory")
	}
	var output bytes.Buffer
	compressor := gzip.NewWriter(&output)
	writer := tar.NewWriter(compressor)
	included := 0
	entries := 0
	var includedBytes int64
	executableFiles := make(map[string]struct{}, len(spec.ExecutableFiles))
	executableFilesSeen := make(map[string]struct{}, len(spec.ExecutableFiles))
	for _, executable := range spec.ExecutableFiles {
		executableFiles[filepath.ToSlash(executable)] = struct{}{}
	}
	err = filepath.WalkDir(root, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk artifact entry %q: %w", safeTerminalText(filePath), walkErr)
		}
		projectRelative, err := filepath.Rel(base, filePath)
		if err != nil {
			return fmt.Errorf("resolve artifact entry path: %w", err)
		}
		projectRelative = filepath.ToSlash(projectRelative)
		if artifactExcluded(projectRelative, spec.Exclude) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relative, err := filepath.Rel(root, filePath)
		if err != nil {
			return fmt.Errorf("resolve artifact-relative path: %w", err)
		}
		if relative == "." {
			return nil
		}
		relative = filepath.ToSlash(relative)
		if hasControlCharacters(relative) {
			return fmt.Errorf("artifact entry path contains control characters")
		}
		entries++
		if entries > maxDeploymentArtifactFiles {
			return fmt.Errorf("artifact contains too many entries")
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect artifact entry %q: %w", safeTerminalText(relative), err)
		}
		pathInfo, err := os.Lstat(filePath)
		if err != nil {
			return fmt.Errorf("recheck artifact entry %q: %w", safeTerminalText(relative), err)
		}
		if !os.SameFile(info, pathInfo) {
			return fmt.Errorf("artifact entry changed during packaging")
		}
		info = pathInfo
		if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return fmt.Errorf("artifact contains an unsupported file type")
		}
		var file *os.File
		var openedInfo os.FileInfo
		if !info.IsDir() {
			file, err = os.Open(filePath)
			if err != nil {
				return fmt.Errorf("open artifact file %q: %w", safeTerminalText(relative), err)
			}
			openedInfo, err = file.Stat()
			if err != nil {
				return errors.Join(fmt.Errorf("inspect opened artifact file %q: %w", safeTerminalText(relative), err), closeArtifactFile(file))
			}
			if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) || openedInfo.Size() != info.Size() {
				return errors.Join(fmt.Errorf("artifact file changed while opening"), closeArtifactFile(file))
			}
			info = openedInfo
			includedBytes += info.Size()
			if includedBytes > maxDeploymentArtifactBytes {
				return errors.Join(fmt.Errorf("artifact exceeds the deployment size limit"), closeArtifactFile(file))
			}
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			if file != nil {
				return errors.Join(fmt.Errorf("create archive header for %q: %w", safeTerminalText(relative), err), closeArtifactFile(file))
			}
			return fmt.Errorf("create archive header for %q: %w", safeTerminalText(relative), err)
		}
		header.Name = relative
		header.Uid, header.Gid = 0, 0
		header.Uname, header.Gname = "", ""
		header.ModTime = time.Time{}
		header.AccessTime, header.ChangeTime = time.Time{}, time.Time{}
		header.Mode &= 0o777
		if _, executable := executableFiles[relative]; executable {
			if info.IsDir() {
				return fmt.Errorf("declared executable artifact path is a directory")
			}
			header.Mode = 0o755
			executableFilesSeen[relative] = struct{}{}
		}
		if err := writer.WriteHeader(header); err != nil {
			if file != nil {
				return errors.Join(fmt.Errorf("write archive header for %q: %w", safeTerminalText(relative), err), closeArtifactFile(file))
			}
			return fmt.Errorf("write archive header for %q: %w", safeTerminalText(relative), err)
		}
		if info.IsDir() {
			return nil
		}
		_, copyErr := io.CopyN(writer, file, info.Size())
		afterInfo, statErr := file.Stat()
		closeErr := file.Close()
		var fileFailures []error
		if copyErr != nil {
			fileFailures = append(fileFailures, fmt.Errorf("copy artifact file %q into archive: %w", safeTerminalText(relative), copyErr))
		}
		if statErr != nil {
			fileFailures = append(fileFailures, fmt.Errorf("recheck artifact file %q after packaging: %w", safeTerminalText(relative), statErr))
		} else if afterInfo.Size() != openedInfo.Size() || !afterInfo.ModTime().Equal(openedInfo.ModTime()) {
			fileFailures = append(fileFailures, fmt.Errorf("artifact file changed while packaging"))
		}
		if closeErr != nil {
			fileFailures = append(fileFailures, fmt.Errorf("close artifact file %q: %w", safeTerminalText(relative), closeErr))
		}
		if len(fileFailures) > 0 {
			return errors.Join(fileFailures...)
		}
		included++
		return nil
	})
	if err == nil && len(executableFilesSeen) != len(executableFiles) {
		for executable := range executableFiles {
			if _, exists := executableFilesSeen[executable]; !exists {
				err = fmt.Errorf("declared executable artifact path %q was not included", executable)
				break
			}
		}
	}
	if err == nil && included == 0 {
		err = fmt.Errorf("artifact directory contains no regular files")
	}
	if closeErr := writer.Close(); closeErr != nil {
		closeErr = fmt.Errorf("close deployment archive: %w", closeErr)
		if err == nil {
			err = closeErr
		} else {
			err = errors.Join(err, closeErr)
		}
	}
	if closeErr := compressor.Close(); closeErr != nil {
		closeErr = fmt.Errorf("close deployment compressor: %w", closeErr)
		if err == nil {
			err = closeErr
		} else {
			err = errors.Join(err, closeErr)
		}
	}
	if err != nil {
		clear(output.Bytes())
		return nil, fmt.Errorf("package deployment artifact: %w", err)
	}
	return output.Bytes(), nil
}

func closeArtifactFile(file *os.File) error {
	if err := file.Close(); err != nil {
		return fmt.Errorf("close artifact file: %w", err)
	}
	return nil
}

func artifactExcluded(relative string, excludes []string) bool {
	for _, excluded := range excludes {
		excluded = path.Clean(filepath.ToSlash(excluded))
		if relative == excluded || strings.HasPrefix(relative, excluded+"/") {
			return true
		}
	}
	return false
}

func environmentFile(values map[string]string) ([]byte, error) {
	keys := make([]string, 0, len(values))
	for key := range values {
		if !environmentNamePattern.MatchString(key) {
			return nil, fmt.Errorf("runtime environment contains an invalid variable name")
		}
		keys = append(keys, key)
	}
	sortStrings(keys)
	var output strings.Builder
	for _, key := range keys {
		value := values[key]
		if hasControlCharacters(value) {
			return nil, fmt.Errorf("runtime environment values must not contain control characters")
		}
		escaped := strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(value)
		output.WriteString(key)
		output.WriteString("=\"")
		output.WriteString(escaped)
		output.WriteString("\"\n")
	}
	return []byte(output.String()), nil
}

func (driver *VPSReleaseDriver) installEnvironment(ctx context.Context, sshConfig VPSSSHConfig, targetPath, backupPath, mode, group string, contents []byte) error {
	if len(contents) == 0 {
		return fmt.Errorf("runtime environment file must contain at least one value")
	}
	if mode == "" {
		mode = "0600"
	}
	parent := path.Dir(targetPath)
	temporary := targetPath + ".ops-new-" + path.Base(backupPath)
	backupTemporary := backupPath + ".ops-new-" + path.Base(backupPath)
	program := "set -eu; umask 077; mkdir -p -- " + shellQuote(parent) + "; " +
		"if [ -L " + shellQuote(targetPath) + " ] || { [ -e " + shellQuote(targetPath) + " ] && [ ! -f " + shellQuote(targetPath) + " ]; }; then exit 2; fi; " +
		"if [ -L " + shellQuote(backupPath) + " ] || { [ -e " + shellQuote(backupPath) + " ] && [ ! -f " + shellQuote(backupPath) + " ]; }; then exit 2; fi; " +
		"if [ -e " + shellQuote(temporary) + " ] || [ -L " + shellQuote(temporary) + " ] || [ -e " + shellQuote(backupTemporary) + " ] || [ -L " + shellQuote(backupTemporary) + " ]; then exit 2; fi; " +
		"trap " + shellQuote("rm -f -- "+shellQuote(temporary)+" "+shellQuote(backupTemporary)) + " 0; " +
		"cat > " + shellQuote(temporary) + "; chmod " + mode + " " + shellQuote(temporary) + "; "
	if group != "" {
		program += "chgrp -- " + shellQuote(group) + " " + shellQuote(temporary) + "; "
	}
	program += "if [ -f " + shellQuote(targetPath) + " ]; then cp -p -- " + shellQuote(targetPath) + " " + shellQuote(backupTemporary) + "; mv -f -- " + shellQuote(backupTemporary) + " " + shellQuote(backupPath) + "; else rm -f -- " + shellQuote(backupPath) + "; fi; " +
		"mv -f -- " + shellQuote(temporary) + " " + shellQuote(targetPath)
	return driver.runRemoteScript(ctx, sshConfig, program, nil, contents)
}

func (driver *VPSReleaseDriver) restoreEnvironment(ctx context.Context, sshConfig VPSSSHConfig, targetPath, backupPath string) error {
	program := "set -eu; if [ -L " + shellQuote(targetPath) + " ] || { [ -e " + shellQuote(targetPath) + " ] && [ ! -f " + shellQuote(targetPath) + " ]; }; then exit 2; fi; " +
		"if [ -L " + shellQuote(backupPath) + " ] || { [ -e " + shellQuote(backupPath) + " ] && [ ! -f " + shellQuote(backupPath) + " ]; }; then exit 2; fi; " +
		"if [ -f " + shellQuote(backupPath) + " ]; then mv -fT -- " + shellQuote(backupPath) + " " + shellQuote(targetPath) + "; else rm -f -- " + shellQuote(targetPath) + "; fi"
	return driver.runRemoteScript(ctx, sshConfig, program, nil, nil)
}

func (driver *VPSReleaseDriver) runRemoteCommand(ctx context.Context, sshConfig VPSSSHConfig, arguments []string, workdir string, environment map[string]string, trailingInput []byte) error {
	program, err := remoteCommandProgram(arguments, workdir)
	if err != nil {
		return err
	}
	return driver.runRemoteScript(ctx, sshConfig, program, environment, trailingInput)
}

func (driver *VPSReleaseDriver) runRemoteCommandWithOutput(ctx context.Context, sshConfig VPSSSHConfig, arguments []string, workdir string, environment map[string]string) error {
	program, err := remoteCommandProgram(arguments, workdir)
	if err != nil {
		return err
	}
	output, err := driver.sshWithCapturedFailureOutput(ctx, sshConfig, "{ "+program+"; } 2>&1", environment, nil)
	if err == nil {
		return nil
	}
	return includeRemoteCommandOutput(err, output, environment)
}

func remoteCommandProgram(arguments []string, workdir string) (string, error) {
	if len(arguments) == 0 || !path.IsAbs(workdir) {
		return "", fmt.Errorf("invalid remote command")
	}
	quoted := make([]string, 0, len(arguments)+4)
	quoted = append(quoted, "cd", "--", shellQuote(workdir), "&&")
	for _, argument := range arguments {
		quoted = append(quoted, shellQuote(argument))
	}
	return strings.Join(quoted, " "), nil
}

const maxRemoteCommandErrorOutputBytes = 32 << 10

func includeRemoteCommandOutput(err error, output []byte, environment map[string]string) error {
	if len(output) == 0 {
		return err
	}
	values := make([]string, 0, len(environment))
	for _, value := range environment {
		if value != "" {
			values = append(values, value)
		}
	}
	text := strings.TrimSpace(redactOperationLogText(string(output), values))
	if text == "" {
		return err
	}
	truncated := len(output) >= maxCapturedSSHOutputBytes
	if len(text) > maxRemoteCommandErrorOutputBytes {
		text = strings.ToValidUTF8(text[len(text)-maxRemoteCommandErrorOutputBytes:], "�")
		truncated = true
	}
	if truncated {
		text = "[earlier remote command output omitted]\n" + text
	}
	return fmt.Errorf("%w\nremote command output:\n%s", err, text)
}

func (driver *VPSReleaseDriver) runRemoteScript(ctx context.Context, sshConfig VPSSSHConfig, program string, environment map[string]string, trailingInput []byte) error {
	return driver.runRemoteScriptWithInputRedactions(ctx, sshConfig, program, environment, trailingInput, nil)
}

func (driver *VPSReleaseDriver) runRemoteScriptWithInputRedactions(ctx context.Context, sshConfig VPSSSHConfig, program string, environment map[string]string, trailingInput []byte, privateInputRedactions []string) error {
	_, err := driver.sshWithOptions(ctx, sshConfig, program, environment, trailingInput, false, false, privateInputRedactions)
	return err
}

func (driver *VPSReleaseDriver) ssh(ctx context.Context, sshConfig VPSSSHConfig, program string, environment map[string]string, trailingInput []byte, capture bool) ([]byte, error) {
	return driver.sshWithOptions(ctx, sshConfig, program, environment, trailingInput, capture, false, nil)
}

func (driver *VPSReleaseDriver) sshWithCapturedFailureOutput(ctx context.Context, sshConfig VPSSSHConfig, program string, environment map[string]string, trailingInput []byte) ([]byte, error) {
	return driver.sshWithOptions(ctx, sshConfig, program, environment, trailingInput, true, true, nil)
}

func (driver *VPSReleaseDriver) sshWithOptions(ctx context.Context, sshConfig VPSSSHConfig, program string, environment map[string]string, trailingInput []byte, capture, keepOutputOnError bool, privateInputRedactions []string) ([]byte, error) {
	sshPath := driver.SSHPath
	if sshPath == "" {
		sshPath = "ssh"
	}
	if err := verifyOpenSSHConfigPin(ctx, sshConfig, sshPath); err != nil {
		return nil, err
	}
	identityFile := sshConfig.IdentityFile
	if sshConfig.HostAlias != "" && len(sshConfig.IdentityFiles) > 0 {
		identityFile = sshConfig.IdentityFiles[0]
	}
	identityFileState := inspectSSHIdentityFile(identityFile)
	arguments := []string{"-v", "-T"}
	if sshConfig.HostAlias == "" {
		arguments = append(arguments, "-p", fmt.Sprint(sshConfig.Port))
	} else {
		pinnedConfigPath, err := writePinnedOpenSSHConfig(sshConfig)
		if err != nil {
			return nil, err
		}
		defer os.Remove(pinnedConfigPath)
		arguments = append(arguments, "-F", pinnedConfigPath)
	}
	arguments = append(arguments,
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "GlobalKnownHostsFile=none",
		"-o", fmt.Sprintf("ConnectTimeout=%d", driver.connectTimeoutSeconds()),
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=2",
	)
	if sshConfig.HostAlias == "" && sshConfig.IdentityFile != "" {
		arguments = append(arguments, "-i", sshConfig.IdentityFile, "-o", "IdentitiesOnly=yes")
	}
	knownHostsFile, err := effectiveKnownHostsPath(sshConfig)
	if err != nil {
		return nil, err
	}
	knownHostsOption, err := openSSHConfigValue(knownHostsFile)
	if err != nil {
		return nil, err
	}
	arguments = append(arguments, "-o", "UserKnownHostsFile="+knownHostsOption)
	destination := sshConfig.HostAlias
	if destination == "" {
		host := sshConfig.Host
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			host = "[" + host + "]"
		}
		destination = sshConfig.User + "@" + host
	}
	remoteCommand := "sh -c " + shellQuote(remoteEnvironmentBootstrap) + " sh sh -c " + shellQuote(program)
	arguments = append(arguments, destination, remoteCommand)
	timeout := driver.SSHCommandTimeout
	if timeout <= 0 {
		timeout = defaultSSHCommandTimeout
	}
	commandContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	command := exec.CommandContext(commandContext, sshPath, arguments...)
	input, err := encodeRemoteEnvironment(environment, trailingInput)
	if err != nil {
		return nil, err
	}
	defer clear(input)
	command.Stdin = bytes.NewReader(input)
	var stdout limitedBuffer
	var stderr sshDiagnosticBuffer
	logging := driver != nil && driver.operationLogs != nil
	var logStdout, logStderr diagnosticCaptureBuffer
	if logging {
		logStdout.limit = maxOperationLogCaptureBytes
		logStderr.limit = maxOperationLogCaptureBytes
	}
	stderr.limit = maxSSHDiagnosticBytes
	defer clear(stderr.data)
	defer clear(logStderr.data)
	if capture {
		stdout.limit = maxCapturedSSHOutputBytes
		if logging {
			command.Stdout = io.MultiWriter(&stdout, &logStdout)
		} else {
			command.Stdout = &stdout
		}
	} else if logging {
		command.Stdout = &logStdout
	} else {
		command.Stdout = io.Discard
	}
	if logging {
		command.Stderr = io.MultiWriter(&stderr, &logStderr)
	} else {
		command.Stderr = &stderr
	}
	if err := command.Run(); err != nil {
		if commandContext.Err() != nil {
			failure := commandContext.Err()
			if logging {
				failure = driver.recordSSHCommandFailure(ctx, program, sshConfig, environment, trailingInput, privateInputRedactions, logStdout.data, logStderr.data, logStdout.truncated || logStderr.truncated || len(stdout.Bytes()) >= maxCapturedSSHOutputBytes, failure)
			}
			clear(stdout.Bytes())
			clear(logStdout.data)
			clear(logStderr.data)
			return nil, failure
		}
		failure := classifySSHCommandFailure(err, stderr.data, stderr.truncated, identityFileState)
		if logging {
			failure = driver.recordSSHCommandFailure(ctx, program, sshConfig, environment, trailingInput, privateInputRedactions, logStdout.data, logStderr.data, logStdout.truncated || logStderr.truncated || len(stdout.Bytes()) >= maxCapturedSSHOutputBytes, failure)
		}
		if keepOutputOnError {
			clear(logStdout.data)
			clear(logStderr.data)
			return stdout.Bytes(), failure
		}
		clear(stdout.Bytes())
		clear(logStdout.data)
		clear(logStderr.data)
		return nil, failure
	}
	clear(logStdout.data)
	clear(logStderr.data)
	return stdout.Bytes(), nil
}

func (driver *VPSReleaseDriver) connectTimeoutSeconds() int {
	if driver != nil && driver.sshConnectTimeoutSeconds > 0 {
		return driver.sshConnectTimeoutSeconds
	}
	return 15
}

func encodeRemoteEnvironment(environment map[string]string, trailing []byte) ([]byte, error) {
	keys := make([]string, 0, len(environment))
	for key, value := range environment {
		if !environmentNamePattern.MatchString(key) || hasControlCharacters(value) {
			return nil, fmt.Errorf("runtime environment contains an invalid name or value")
		}
		keys = append(keys, key)
	}
	sortStrings(keys)
	var output bytes.Buffer
	for _, key := range keys {
		encoded := base64.StdEncoding.EncodeToString([]byte(environment[key]))
		output.WriteString(key)
		output.WriteByte('=')
		output.WriteString(encoded)
		output.WriteByte('\n')
	}
	output.WriteByte('\n')
	output.Write(trailing)
	return output.Bytes(), nil
}

func (driver *VPSReleaseDriver) readlink(ctx context.Context, sshConfig VPSSSHConfig, target string) (string, error) {
	program := "set -eu; if [ -L " + shellQuote(target) + " ]; then readlink -- " + shellQuote(target) + "; fi"
	output, err := driver.ssh(ctx, sshConfig, program, nil, nil, true)
	if err != nil {
		return "", err
	}
	resolved := strings.TrimSuffix(string(output), "\n")
	if resolved != "" && !path.IsAbs(resolved) {
		resolved = path.Join(path.Dir(target), resolved)
	}
	return resolved, nil
}

func (driver *VPSReleaseDriver) setCurrent(ctx context.Context, sshConfig VPSSSHConfig, current, target string) error {
	if !path.IsAbs(current) || !path.IsAbs(target) {
		return fmt.Errorf("invalid release pointer path")
	}
	temporary := current + ".ops-new-" + path.Base(target)
	program := "set -eu; umask 077; mkdir -p -- " + shellQuote(path.Dir(current)) + "; rm -f -- " + shellQuote(temporary) + "; ln -s -- " + shellQuote(target) + " " + shellQuote(temporary) + "; mv -Tf -- " + shellQuote(temporary) + " " + shellQuote(current)
	return driver.runRemoteScript(ctx, sshConfig, program, nil, nil)
}

func (driver *VPSReleaseDriver) restoreCurrent(ctx context.Context, sshConfig VPSSSHConfig, current, target string) error {
	if target == "" {
		program := "rm -f -- " + shellQuote(current)
		return driver.runRemoteScript(ctx, sshConfig, program, nil, nil)
	}
	return driver.setCurrent(ctx, sshConfig, current, target)
}

func (driver *VPSReleaseDriver) abortUnactivated(ctx context.Context, sshConfig VPSSSHConfig, releasePath string, binding VPSProjectTarget, environmentBackup string) error {
	var failures []error
	if err := driver.removeRemote(ctx, sshConfig, releasePath); err != nil {
		failures = append(failures, fmt.Errorf("remove unactivated release: %w", err))
	}
	if environmentBackup != "" {
		if err := driver.restoreEnvironment(ctx, sshConfig, binding.EnvironmentFile, environmentBackup); err != nil {
			failures = append(failures, fmt.Errorf("restore previous runtime environment: %w", err))
		}
	}
	if len(failures) > 0 {
		return recoveryFailedWithCauses(failures...)
	}
	return nil
}

func recoveryFailedWithCauses(causes ...error) error {
	failures := append([]error{AdapterError{Code: "recovery_failed"}}, causes...)
	return errors.Join(failures...)
}

func (driver *VPSReleaseDriver) recoverRuntime(ctx context.Context, sshConfig VPSSSHConfig, runtime RuntimeSpec, health HealthCheckSpec, binding VPSProjectTarget, currentPath, oldCurrent, environmentBackup string, restoreEnvironment bool) (bool, error) {
	var failures []error
	if restoreEnvironment && environmentBackup != "" {
		if err := driver.restoreEnvironment(ctx, sshConfig, binding.EnvironmentFile, environmentBackup); err != nil {
			failures = append(failures, fmt.Errorf("restore previous runtime environment: %w", err))
		}
	}
	pointerErr := driver.restoreCurrent(ctx, sshConfig, currentPath, oldCurrent)
	pointerRestored := pointerErr == nil
	if pointerErr != nil {
		failures = append(failures, fmt.Errorf("restore previous code release pointer: %w", pointerErr))
	}
	publicRootRestored := false
	if pointerRestored {
		if err := driver.recoverPublicRoot(ctx, sshConfig, runtime, binding, oldCurrent != ""); err != nil {
			failures = append(failures, fmt.Errorf("restore previous public root: %w", err))
		} else {
			publicRootRestored = true
		}
	}
	if err := driver.restartRuntime(ctx, sshConfig, runtime, binding.Service); err != nil {
		failures = append(failures, fmt.Errorf("restart project service during recovery: %w", err))
	} else if health.Path != "" && publicRootRestored {
		if err := driver.waitRuntimeHealth(ctx, sshConfig, health, binding.HealthBaseURL); err != nil {
			failures = append(failures, fmt.Errorf("verify project health during recovery: %w", err))
		}
	}
	if len(failures) > 0 {
		return pointerRestored, recoveryFailedWithCauses(failures...)
	}
	return pointerRestored, nil
}

func (driver *VPSReleaseDriver) removeRemote(ctx context.Context, sshConfig VPSSSHConfig, target string) error {
	if !path.IsAbs(target) {
		return fmt.Errorf("invalid remote cleanup path")
	}
	return driver.runRemoteScript(ctx, sshConfig, "rm -rf -- "+shellQuote(target), nil, nil)
}

func (driver *VPSReleaseDriver) checkUserService(ctx context.Context, sshConfig VPSSSHConfig, service string) error {
	if service == "" {
		return fmt.Errorf("systemd service binding is missing")
	}
	program := "set -eu; state=$(systemctl --user show --property=LoadState --value -- " + shellQuote(service) + "); [ \"$state\" = loaded ]"
	return driver.runRemoteScript(ctx, sshConfig, program, nil, nil)
}

func (driver *VPSReleaseDriver) restartService(ctx context.Context, sshConfig VPSSSHConfig, service, scope string) error {
	if service == "" {
		return fmt.Errorf("systemd service binding is missing")
	}
	command := "sudo -n systemctl restart -- " + shellQuote(service)
	if scope == "user" {
		command = "systemctl --user restart -- " + shellQuote(service)
	}
	return driver.runRemoteScript(ctx, sshConfig, command, nil, nil)
}

func (driver *VPSReleaseDriver) restartRuntime(ctx context.Context, sshConfig VPSSSHConfig, runtime RuntimeSpec, service string) error {
	if runtime.Kind == "static" {
		return nil
	}
	if runtime.Kind != "systemd" {
		return fmt.Errorf("unsupported runtime type")
	}
	service = effectiveRuntimeServiceName(runtime, service)
	return driver.restartService(ctx, sshConfig, service, runtime.SystemdScope)
}

func (driver *VPSReleaseDriver) verifyRuntimeIdentity(ctx context.Context, sshConfig VPSSSHConfig, runtime RuntimeSpec, service, releasePath string, executableFiles []string) error {
	if runtime.Kind == "static" {
		return nil
	}
	if runtime.Kind != "systemd" {
		return fmt.Errorf("unsupported runtime type")
	}
	service = effectiveRuntimeServiceName(runtime, service)
	if service == "" {
		return fmt.Errorf("systemd service binding is missing")
	}
	script, err := runtimeIdentityVerificationScript(runtime, service, releasePath, executableFiles, driver.HealthAttempts, driver.PollInterval)
	if err != nil {
		return err
	}
	diagnostic, err := driver.sshWithCapturedFailureOutput(ctx, sshConfig, script, nil, nil)
	if err != nil {
		message := fmt.Sprintf("systemd unit %q did not serve the activated release at %q", service, releasePath)
		if detail := strings.TrimSpace(string(diagnostic)); detail != "" {
			message += ": " + detail
		}
		clear(diagnostic)
		return fmt.Errorf("%s: %w", message, err)
	}
	clear(diagnostic)
	return nil
}

func runtimeIdentityVerificationScript(runtime RuntimeSpec, service, releasePath string, executableFiles []string, attempts int, interval time.Duration) (string, error) {
	if !path.IsAbs(releasePath) {
		return "", fmt.Errorf("activated release path must be absolute")
	}
	if attempts <= 0 {
		attempts = 20
	}
	intervalSeconds := int(interval / time.Second)
	if intervalSeconds < 1 {
		intervalSeconds = 1
	}
	systemctl := "sudo -n systemctl"
	privilege := "sudo -n "
	if runtime.SystemdScope == "user" {
		systemctl = "systemctl --user"
		privilege = ""
	}

	var script strings.Builder
	script.WriteString("set -u\nattempt=0\nlast_error='systemd unit is not active'\n")
	script.WriteString("while [ \"$attempt\" -lt " + fmt.Sprint(attempts) + " ]; do\n")
	script.WriteString("  attempt=$((attempt + 1))\n")
	script.WriteString("  active_state=$(" + systemctl + " show --property=ActiveState --value -- " + shellQuote(service) + " 2>/dev/null || true)\n")
	script.WriteString("  main_pid=$(" + systemctl + " show --property=MainPID --value -- " + shellQuote(service) + " 2>/dev/null || true)\n")
	script.WriteString("  if [ \"$active_state\" != active ]; then\n")
	script.WriteString("    last_error=\"systemd unit is not active (state: ${active_state:-unknown})\"\n")
	script.WriteString("  else\n")
	script.WriteString("    case \"$main_pid\" in ''|*[!0-9]*) last_error='systemd unit has no valid MainPID' ;;\n")
	script.WriteString("      *) if [ \"$main_pid\" -eq 0 ]; then last_error='systemd unit has no running MainPID'; else\n")
	script.WriteString("        identity_ok=1\n")
	if len(executableFiles) > 0 {
		script.WriteString("        actual_exe=$(" + privilege + "readlink -f -- \"/proc/$main_pid/exe\" 2>/dev/null || true)\n")
		script.WriteString("        executable_ok=0\n")
		expectedExecutables := make([]string, 0, len(executableFiles))
		for index, executable := range executableFiles {
			if err := validateProjectRelativePath(executable, false); err != nil {
				return "", fmt.Errorf("invalid artifact executable path: %w", err)
			}
			expectedPath := path.Join(releasePath, filepath.ToSlash(executable))
			expectedExecutables = append(expectedExecutables, expectedPath)
			script.WriteString("        expected_exe_" + fmt.Sprint(index) + "=$(" + privilege + "readlink -f -- " + shellQuote(expectedPath) + " 2>/dev/null || true)\n")
			script.WriteString("        if [ -n \"$expected_exe_" + fmt.Sprint(index) + "\" ] && [ \"$actual_exe\" = \"$expected_exe_" + fmt.Sprint(index) + "\" ]; then executable_ok=1; fi\n")
		}
		expectedDescription := strings.Join(expectedExecutables, ", ")
		script.WriteString("        expected_executables=" + shellQuote(expectedDescription) + "\n")
		script.WriteString("        if [ \"$executable_ok\" -ne 1 ]; then identity_ok=0; last_error=\"MainPID $main_pid runs ${actual_exe:-an unknown executable}, not an expected release executable: $expected_executables\"; fi\n")
	}
	for _, port := range runtime.ListenerPorts {
		if port < 1 || port > 65535 {
			return "", fmt.Errorf("listener port %d is outside the valid range", port)
		}
		script.WriteString("        if [ \"$identity_ok\" -eq 1 ]; then\n")
		script.WriteString("          listeners=$(" + privilege + "ss -H -ltnp " + shellQuote(fmt.Sprintf("sport = :%d", port)) + " 2>/dev/null || true)\n")
		script.WriteString("          if ! printf '%s\\n' \"$listeners\" | grep -Eq 'pid='\"$main_pid\"'([,)]|$)'; then identity_ok=0; last_error=\"listener port " + fmt.Sprint(port) + " is not owned by MainPID $main_pid (ss: $listeners)\"; fi\n")
		script.WriteString("        fi\n")
	}
	script.WriteString("        if [ \"$identity_ok\" -eq 1 ]; then exit 0; fi\n")
	script.WriteString("      fi ;;\n")
	script.WriteString("    esac\n")
	script.WriteString("  fi\n")
	script.WriteString("  if [ \"$attempt\" -lt " + fmt.Sprint(attempts) + " ]; then sleep " + fmt.Sprint(intervalSeconds) + "; fi\n")
	expectedRelease := "release path " + releasePath
	if len(executableFiles) > 0 {
		paths := make([]string, 0, len(executableFiles))
		for _, executable := range executableFiles {
			paths = append(paths, path.Join(releasePath, filepath.ToSlash(executable)))
		}
		expectedRelease = "release executable(s): " + strings.Join(paths, ", ")
	}
	script.WriteString("done\nprintf 'NexssOPS runtime identity verification failed for unit %s (expected %s): %s\\n' " + shellQuote(service) + " " + shellQuote(expectedRelease) + " \"$last_error\"\nexit 1\n")
	return script.String(), nil
}

func (driver *VPSReleaseDriver) waitRuntimeHealth(ctx context.Context, sshConfig VPSSSHConfig, health HealthCheckSpec, baseURL string) error {
	if health.RunFrom != "target" {
		return driver.waitHealth(ctx, health, baseURL)
	}
	if baseURL == "" {
		return fmt.Errorf("health endpoint is not configured in the private target profile")
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return fmt.Errorf("invalid health base URL")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + health.Path
	parsed.RawPath = ""
	parsed.RawQuery = ""
	endpoint := parsed.String()
	attempts := driver.HealthAttempts
	if attempts <= 0 {
		attempts = 20
	}
	interval := driver.PollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	intervalSeconds := int(interval / time.Second)
	if intervalSeconds < 1 {
		intervalSeconds = 1
	}
	program := "set -eu; attempt=0; while [ \"$attempt\" -lt " + fmt.Sprint(attempts) + " ]; do " +
		"status=$(curl --silent --show-error --output /dev/null --write-out '%{http_code}' --max-time " + fmt.Sprint(health.TimeoutSeconds) + " " + shellQuote(endpoint) + ") || status=000; " +
		"case \"$status\" in 2??) exit 0 ;; esac; " +
		"attempt=$((attempt + 1)); if [ \"$attempt\" -lt " + fmt.Sprint(attempts) + " ]; then sleep " + fmt.Sprint(intervalSeconds) + "; fi; done; exit 1"
	if err := driver.runRemoteScript(ctx, sshConfig, program, nil, nil); err != nil {
		return fmt.Errorf("target-side health probe did not pass")
	}
	return nil
}

func (driver *VPSReleaseDriver) waitHealth(ctx context.Context, health HealthCheckSpec, baseURL string) error {
	if baseURL == "" {
		return fmt.Errorf("health endpoint is not configured in the private target profile")
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return fmt.Errorf("invalid health base URL")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + health.Path
	parsed.RawPath = ""
	client := driver.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: time.Duration(health.TimeoutSeconds) * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	}
	attempts := driver.HealthAttempts
	if attempts <= 0 {
		attempts = 20
	}
	interval := driver.PollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		requestContext, cancel := context.WithTimeout(ctx, time.Duration(health.TimeoutSeconds)*time.Second)
		request, err := http.NewRequestWithContext(requestContext, http.MethodGet, parsed.String(), nil)
		if err == nil {
			response, requestErr := client.Do(request)
			if requestErr == nil {
				_ = response.Body.Close()
				if response.StatusCode >= 200 && response.StatusCode < 300 {
					cancel()
					return nil
				}
				lastErr = fmt.Errorf("health endpoint returned HTTP %d", response.StatusCode)
			} else {
				lastErr = requestErr
			}
		} else {
			lastErr = err
		}
		cancel()
		if attempt+1 < attempts {
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	if lastErr == nil {
		lastErr = errors.New("health endpoint did not respond")
	}
	return lastErr
}

func (driver *VPSReleaseDriver) provisionRedisACL(ctx context.Context, profile VPSProfile, spec RedisACLSpec, adminPassword, projectPassword string) error {
	if profile.Redis == nil {
		return fmt.Errorf("Redis provisioning target is not configured")
	}
	target := *profile.Redis
	if spec.RequireTLS && !target.TLS {
		return fmt.Errorf("this project requires Redis TLS in the private target profile")
	}
	command := []string{"redis-cli", "-h", target.Host, "-p", fmt.Sprint(target.Port), "--user", target.AdminUser, "--no-auth-warning"}
	if target.TLS {
		command = append(command, "--tls")
	}
	adminEnvironment := map[string]string{"REDISCLI_AUTH": adminPassword}
	return driver.runRemoteCommand(ctx, profile.SSH, append(command, "--raw"), "/", adminEnvironment, remoteRedisCommand(target, spec, projectPassword))
}

func (driver *VPSReleaseDriver) newReleaseID() (string, error) {
	now := time.Now
	if driver.Now != nil {
		now = driver.Now
	}
	var entropy [4]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	id := now().UTC().Format("20060102T150405Z") + "-" + fmt.Sprintf("%x", entropy[:])
	if !safeReleaseIDPattern.MatchString(id) {
		return "", fmt.Errorf("generated release identifier failed validation")
	}
	return id, nil
}

func pathWithinReleaseRoot(root, target string) bool {
	prefix := path.Join(root, "releases") + "/"
	return strings.HasPrefix(target, prefix) && path.Clean(target) == target
}

func isReleaseDirectoryPointer(target string) bool {
	return path.IsAbs(target) && path.Clean(target) == target &&
		path.Base(path.Dir(target)) == "releases" && safeReleaseIDPattern.MatchString(path.Base(target))
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func cloneStringMap(values map[string]string) map[string]string {
	clone := make(map[string]string, len(values)+1)
	for key, value := range values {
		clone[key] = value
	}
	return clone
}
