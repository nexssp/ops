package project

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	targetInspectConnectTimeoutSeconds = 5
	targetInspectCommandTimeout        = 10 * time.Second
)

type targetRemoteInspector interface {
	InspectAccount(ctx context.Context, sshConfig VPSSSHConfig) targetRemoteAccountSnapshot
	CheckBinding(ctx context.Context, sshConfig VPSSSHConfig, binding VPSProjectTarget, runtime RuntimeSpec) targetRemoteCheckReport
	CreateDirectories(ctx context.Context, sshConfig VPSSSHConfig, directories []remoteDirectorySpec) error
}

type remoteDirectorySpec struct {
	Path string
	Mode string
}

type targetRemoteAccountSnapshot struct {
	Reachable     bool
	Err           error
	RemoteUser    string
	HomeDir       string
	HomeFolders   []string
	AppFolders    []string
	BackupFolders []string
}

type remotePathKind string

const (
	remotePathExistsDir     remotePathKind = "dir"
	remotePathExistsFile    remotePathKind = "file"
	remotePathExistsSymlink remotePathKind = "symlink"
	remotePathMissing       remotePathKind = "missing"
	remotePathOther         remotePathKind = "other"
)

type remotePathCheck struct {
	Label        string
	Path         string
	Kind         remotePathKind
	ParentExists bool
	Writable     bool
	ExpectFile   bool
	Creatable    bool
	CreateMode   string
	Mismatch     string
}

type targetRemoteCheckReport struct {
	Reachable      bool
	Err            error
	RemoteUser     string
	HomeDir        string
	PathChecks     []remotePathCheck
	ServiceChecked bool
	ServiceFound   bool
	ServiceName    string
}

type sshTargetRemoteInspector struct {
	sshPath string
}

func (inspector sshTargetRemoteInspector) driver() *VPSReleaseDriver {
	return &VPSReleaseDriver{
		SSHPath:                  inspector.sshPath,
		SSHCommandTimeout:        targetInspectCommandTimeout,
		sshConnectTimeoutSeconds: targetInspectConnectTimeoutSeconds,
	}
}

const remoteInspectAccountScript = `set -eu
printf 'NEXSS_OPS_PROBE=1\n'
printf 'USER=%s\n' "$(id -un 2>/dev/null || printf '%s' "${USER:-}")"
HOME_RESOLVED="$(cd ~ 2>/dev/null && pwd || printf '%s' "${HOME:-}")"
printf 'HOME=%s\n' "$HOME_RESOLVED"
if [ -n "$HOME_RESOLVED" ] && [ -d "$HOME_RESOLVED" ]; then
  count=0
  for entry in "$HOME_RESOLVED"/*; do
    [ -e "$entry" ] || [ -L "$entry" ] || continue
    [ -d "$entry" ] || continue
    name="${entry##*/}"
    printf 'HOME_DIR=%s\n' "$name"
    count=$((count + 1))
    [ "$count" -ge 30 ] && break
  done
  for sub in apps backups; do
    if [ -d "$HOME_RESOLVED/$sub" ]; then
      subcount=0
      for entry in "$HOME_RESOLVED/$sub"/*; do
        [ -e "$entry" ] || [ -L "$entry" ] || continue
        [ -d "$entry" ] || continue
        name="${entry##*/}"
        if [ "$sub" = "apps" ]; then
          printf 'APPS_DIR=%s\n' "$name"
        else
          printf 'BACKUPS_DIR=%s\n' "$name"
        fi
        subcount=$((subcount + 1))
        [ "$subcount" -ge 20 ] && break
      done
    fi
  done
fi
`

const remoteCheckBindingScript = `set -eu
printf 'NEXSS_OPS_PROBE=1\n'
printf 'USER=%s\n' "$(id -un 2>/dev/null || printf '%s' "${USER:-}")"
HOME_RESOLVED="$(cd ~ 2>/dev/null && pwd || printf '%s' "${HOME:-}")"
printf 'HOME=%s\n' "$HOME_RESOLVED"
count="${NEXSS_OPS_CHECK_COUNT:-0}"
index=0
while [ "$index" -lt "$count" ]; do
  eval "target_path=\${NEXSS_OPS_CHECK_PATH_${index}:-}"
  kind="other"
  parent_exists="0"
  writable="0"
  if [ -n "$target_path" ]; then
    parent_dir=$(dirname -- "$target_path")
    if [ -d "$parent_dir" ]; then
      parent_exists="1"
    fi
    if [ -L "$target_path" ]; then
      kind="symlink"
      if [ -w "$target_path" ]; then writable="1"; fi
    elif [ -d "$target_path" ]; then
      kind="dir"
      if [ -w "$target_path" ]; then writable="1"; fi
    elif [ -f "$target_path" ]; then
      kind="file"
      if [ -w "$target_path" ]; then writable="1"; fi
    elif [ ! -e "$target_path" ]; then
      kind="missing"
      ancestor="$parent_dir"
      while [ -n "$ancestor" ] && [ "$ancestor" != "/" ] && [ ! -e "$ancestor" ]; do
        ancestor=$(dirname -- "$ancestor")
      done
      if [ -d "$ancestor" ] && [ -w "$ancestor" ]; then
        writable="1"
      fi
    fi
  fi
  printf 'PATH_%d=%s|%s|%s\n' "$index" "$kind" "$parent_exists" "$writable"
  index=$((index + 1))
done
if [ -n "${NEXSS_OPS_CHECK_SERVICE:-}" ]; then
  if command -v systemctl >/dev/null 2>&1; then
    if [ "${NEXSS_OPS_CHECK_SYSTEMD_SCOPE:-}" = "user" ]; then
      if systemctl --user cat -- "$NEXSS_OPS_CHECK_SERVICE" >/dev/null 2>&1; then
        printf 'SERVICE=found\n'
      else
        printf 'SERVICE=missing\n'
      fi
    else
      if systemctl cat -- "$NEXSS_OPS_CHECK_SERVICE" >/dev/null 2>&1; then
        printf 'SERVICE=found\n'
      else
        printf 'SERVICE=missing\n'
      fi
    fi
  fi
fi
`

const remoteCreateDirectoriesScript = `set -eu
count="${NEXSS_OPS_MKDIR_COUNT:-0}"
index=0
while [ "$index" -lt "$count" ]; do
  eval "target_path=\${NEXSS_OPS_MKDIR_PATH_${index}:-}"
  eval "target_mode=\${NEXSS_OPS_MKDIR_MODE_${index}:-}"
  case "$target_path" in /*) ;; *) exit 2 ;; esac
  case "$target_mode" in 0700|0750|0755) ;; *) exit 2 ;; esac
  if [ -e "$target_path" ] || [ -L "$target_path" ]; then
    if [ ! -d "$target_path" ] || [ -L "$target_path" ]; then
      exit 3
    fi
  else
    mkdir -p -- "$target_path"
    chmod "$target_mode" -- "$target_path"
  fi
  index=$((index + 1))
done
`

func (inspector sshTargetRemoteInspector) InspectAccount(ctx context.Context, sshConfig VPSSSHConfig) targetRemoteAccountSnapshot {
	if err := sshConfig.Validate(); err != nil {
		return targetRemoteAccountSnapshot{Err: err}
	}
	output, err := inspector.driver().sshWithOptions(ctx, sshConfig, remoteInspectAccountScript, nil, nil, true, false, nil)
	if err != nil {
		return targetRemoteAccountSnapshot{Err: err}
	}
	return parseRemoteAccountSnapshot(output)
}

func parseRemoteAccountSnapshot(output []byte) targetRemoteAccountSnapshot {
	snapshot := targetRemoteAccountSnapshot{}
	probed := false
	for _, rawLine := range strings.Split(string(output), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch key {
		case "NEXSS_OPS_PROBE":
			if value == "1" {
				probed = true
			}
		case "USER":
			if !hasControlCharacters(value) {
				snapshot.RemoteUser = value
			}
		case "HOME":
			if validateRemoteAbsolutePath(value) == nil {
				snapshot.HomeDir = path.Clean(value)
			}
		case "HOME_DIR":
			if isSafeFolderEntryName(value) {
				snapshot.HomeFolders = append(snapshot.HomeFolders, value)
			}
		case "APPS_DIR":
			if isSafeFolderEntryName(value) {
				snapshot.AppFolders = append(snapshot.AppFolders, value)
			}
		case "BACKUPS_DIR":
			if isSafeFolderEntryName(value) {
				snapshot.BackupFolders = append(snapshot.BackupFolders, value)
			}
		}
	}
	if !probed {
		return targetRemoteAccountSnapshot{}
	}
	snapshot.Reachable = true
	sort.Strings(snapshot.HomeFolders)
	sort.Strings(snapshot.AppFolders)
	sort.Strings(snapshot.BackupFolders)
	return snapshot
}

func isSafeFolderEntryName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/") && !hasControlCharacters(name)
}

func (inspector sshTargetRemoteInspector) CheckBinding(ctx context.Context, sshConfig VPSSSHConfig, binding VPSProjectTarget, runtime RuntimeSpec) targetRemoteCheckReport {
	checks := plannedBindingPathChecks(binding)
	service := effectiveRuntimeServiceName(runtime, binding.Service)
	report := targetRemoteCheckReport{
		PathChecks:  checks,
		ServiceName: service,
	}
	if err := sshConfig.Validate(); err != nil {
		report.Err = err
		annotateLocalPathMismatches(sshConfig, &report)
		return report
	}

	env := make(map[string]string, len(checks)+3)
	env["NEXSS_OPS_CHECK_COUNT"] = strconv.Itoa(len(checks))
	for index, check := range checks {
		env[fmt.Sprintf("NEXSS_OPS_CHECK_PATH_%d", index)] = check.Path
	}
	if runtime.Kind == "systemd" && service != "" {
		env["NEXSS_OPS_CHECK_SERVICE"] = service
		if runtime.SystemdScope != "" {
			env["NEXSS_OPS_CHECK_SYSTEMD_SCOPE"] = runtime.SystemdScope
		}
	}
	output, err := inspector.driver().sshWithOptions(ctx, sshConfig, remoteCheckBindingScript, env, nil, true, false, nil)
	if err != nil {
		report.Err = err
		annotateLocalPathMismatches(sshConfig, &report)
		return report
	}
	parsed := parseRemoteCheckReport(output, checks, service)
	annotateLocalPathMismatches(sshConfig, &parsed)
	return parsed
}

func plannedBindingPathChecks(binding VPSProjectTarget) []remotePathCheck {
	checks := make([]remotePathCheck, 0, 5)
	if binding.Root != "" {
		checks = append(checks, remotePathCheck{
			Label:      "Remote release root",
			Path:       path.Clean(binding.Root),
			Creatable:  true,
			CreateMode: "0750",
		})
	}
	if binding.BackupRoot != "" {
		checks = append(checks, remotePathCheck{
			Label:      "Remote backup root",
			Path:       path.Clean(binding.BackupRoot),
			Creatable:  true,
			CreateMode: "0700",
		})
	}
	if binding.PublicRoot != "" {
		checks = append(checks, remotePathCheck{
			Label: "External public root",
			Path:  path.Clean(binding.PublicRoot),
		})
	}
	if binding.EnvironmentFile != "" {
		envDir := path.Dir(path.Clean(binding.EnvironmentFile))
		if envDir != "/" && envDir != path.Clean(binding.Root) {
			checks = append(checks, remotePathCheck{
				Label:      "Environment file folder",
				Path:       envDir,
				Creatable:  true,
				CreateMode: "0700",
			})
		}
		checks = append(checks, remotePathCheck{
			Label:      "Environment file",
			Path:       path.Clean(binding.EnvironmentFile),
			ExpectFile: true,
		})
	}
	return checks
}

func parseRemoteCheckReport(output []byte, planned []remotePathCheck, serviceName string) targetRemoteCheckReport {
	checks := make([]remotePathCheck, len(planned))
	copy(checks, planned)
	report := targetRemoteCheckReport{
		PathChecks:  checks,
		ServiceName: serviceName,
	}
	probed := false
	for _, rawLine := range strings.Split(string(output), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch {
		case key == "NEXSS_OPS_PROBE" && value == "1":
			probed = true
		case key == "USER" && !hasControlCharacters(value):
			report.RemoteUser = value
		case key == "HOME" && validateRemoteAbsolutePath(value) == nil:
			report.HomeDir = path.Clean(value)
		case key == "SERVICE":
			report.ServiceChecked = true
			report.ServiceFound = value == "found"
		case strings.HasPrefix(key, "PATH_"):
			index, err := strconv.Atoi(strings.TrimPrefix(key, "PATH_"))
			if err != nil || index < 0 || index >= len(report.PathChecks) {
				continue
			}
			parts := strings.Split(value, "|")
			if len(parts) != 3 {
				continue
			}
			check := &report.PathChecks[index]
			check.Kind = remotePathKind(parts[0])
			check.ParentExists = parts[1] == "1"
			check.Writable = parts[2] == "1"
			check.Mismatch = remotePathCheckMismatch(*check)
		}
	}
	if !probed {
		return targetRemoteCheckReport{PathChecks: checks, ServiceName: serviceName}
	}
	report.Reachable = true
	return report
}

func remotePathCheckMismatch(check remotePathCheck) string {
	if check.ExpectFile {
		switch check.Kind {
		case remotePathExistsDir:
			return "exists as a directory, expected a file"
		case remotePathExistsSymlink:
			return "exists as a symlink; OPS expects a regular environment file"
		case remotePathOther:
			return "exists as a non-regular file"
		}
		return ""
	}
	switch check.Kind {
	case remotePathExistsFile:
		return "exists as a file, expected a directory"
	case remotePathOther:
		return "exists as a non-directory entry"
	case remotePathExistsDir:
		if !check.Writable {
			return "directory is not writable by this SSH account"
		}
	case remotePathMissing:
		if !check.Writable {
			return "nearest existing parent directory is not writable by this SSH account"
		}
	}
	return ""
}

func annotateLocalPathMismatches(sshConfig VPSSSHConfig, report *targetRemoteCheckReport) {
	if report == nil || sshConfig.User == "" {
		return
	}
	for index := range report.PathChecks {
		check := &report.PathChecks[index]
		if report.RemoteUser != "" && report.RemoteUser != sshConfig.User {
			note := fmt.Sprintf("remote SSH identity is %s, but selected SSH user is %s", report.RemoteUser, sshConfig.User)
			if check.Mismatch == "" {
				check.Mismatch = note
			} else if !strings.Contains(check.Mismatch, note) {
				check.Mismatch += "; " + note
			}
		}
		owner := pathHomeUser(check.Path)
		if owner != "" && owner != sshConfig.User {
			note := fmt.Sprintf("path is under /home/%s, but selected SSH user is %s", owner, sshConfig.User)
			if check.Mismatch == "" {
				check.Mismatch = note
			} else if !strings.Contains(check.Mismatch, note) {
				check.Mismatch += "; " + note
			}
		}
	}
}

func (inspector sshTargetRemoteInspector) CreateDirectories(ctx context.Context, sshConfig VPSSSHConfig, directories []remoteDirectorySpec) error {
	if len(directories) == 0 {
		return nil
	}
	if err := sshConfig.Validate(); err != nil {
		return err
	}
	env := make(map[string]string, len(directories)*2+1)
	env["NEXSS_OPS_MKDIR_COUNT"] = strconv.Itoa(len(directories))
	for index, directory := range directories {
		if err := validateRemoteAbsolutePath(directory.Path); err != nil {
			return fmt.Errorf("invalid remote directory path: %w", err)
		}
		if remotePathInsidePublicWebDir(directory.Path) {
			return fmt.Errorf("refusing to create directory inside a public web directory")
		}
		mode := directory.Mode
		if mode == "" {
			mode = "0750"
		}
		if mode != "0700" && mode != "0750" && mode != "0755" {
			return fmt.Errorf("unsupported remote directory mode %q", mode)
		}
		env[fmt.Sprintf("NEXSS_OPS_MKDIR_PATH_%d", index)] = path.Clean(directory.Path)
		env[fmt.Sprintf("NEXSS_OPS_MKDIR_MODE_%d", index)] = mode
	}
	_, err := inspector.driver().sshWithOptions(ctx, sshConfig, remoteCreateDirectoriesScript, env, nil, false, false, nil)
	return err
}

func creatableMissingRemoteDirectories(report targetRemoteCheckReport) []remoteDirectorySpec {
	if !report.Reachable {
		return nil
	}
	seen := make(map[string]struct{})
	dirs := make([]remoteDirectorySpec, 0, len(report.PathChecks))
	for _, check := range report.PathChecks {
		if !check.Creatable || check.Kind != remotePathMissing || !check.Writable || check.Mismatch != "" {
			continue
		}
		if remotePathInsidePublicWebDir(check.Path) {
			continue
		}
		cleaned := path.Clean(check.Path)
		if _, exists := seen[cleaned]; exists {
			continue
		}
		seen[cleaned] = struct{}{}
		mode := check.CreateMode
		if mode == "" {
			mode = "0750"
		}
		dirs = append(dirs, remoteDirectorySpec{Path: cleaned, Mode: mode})
	}
	sort.Slice(dirs, func(i, j int) bool {
		if len(dirs[i].Path) != len(dirs[j].Path) {
			return len(dirs[i].Path) < len(dirs[j].Path)
		}
		return dirs[i].Path < dirs[j].Path
	})
	return dirs
}

func pathHomeUser(remotePath string) string {
	cleaned := path.Clean(remotePath)
	if !strings.HasPrefix(cleaned, "/home/") {
		return ""
	}
	rest := strings.TrimPrefix(cleaned, "/home/")
	user, _, _ := strings.Cut(rest, "/")
	if user == "" || user == "." || user == ".." {
		return ""
	}
	return user
}
