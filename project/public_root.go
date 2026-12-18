package project

import (
	"context"
	"fmt"
)

func publicRootPreflight(root, publicRoot, target, backup string) string {
	return `set -eu; root=` + shellQuote(root) + `; public=` + shellQuote(publicRoot) + `; target=` + shellQuote(target) + `; backup=` + shellQuote(backup) + `
check_components() {
  candidate=$1
  case "$candidate" in /*) ;; *) exit 2 ;; esac
  rest=${candidate#/}
  current=
  while [ -n "$rest" ]; do
    component=${rest%%/*}
    if [ "$component" = "$rest" ]; then rest=; else rest=${rest#*/}; fi
    [ -n "$component" ] || continue
    current="$current/$component"
    [ ! -L "$current" ] || exit 2
  done
}
check_components "$root"
parent=${public%/*}
check_components "$parent"
[ -d "$parent" ] && [ ! -L "$parent" ] || exit 2
if [ -L "$public" ]; then
  [ "$(readlink -- "$public")" = "$target" ] || exit 2
elif [ -e "$public" ]; then
  [ -d "$public" ] && [ ! -L "$public" ] || exit 2
  [ ! -e "$backup" ] && [ ! -L "$backup" ] || exit 2
else
  [ ! -e "$backup" ] && [ ! -L "$backup" ] || exit 2
fi
probe=$(mktemp -d "$parent/.nexss-ops-link-check.XXXXXXXX")
ln -s -- "$target" "$probe/link"
rm -- "$probe/link"
rmdir -- "$probe"`
}

func validatePublicRootScript(root, publicRoot, target, backup string) string {
	return publicRootPreflight(root, publicRoot, target, backup)
}

func ensurePublicRootLinkScript(root, publicRoot, target, backup string) string {
	return publicRootPreflight(root, publicRoot, target, backup) + `
if [ -L "$public" ]; then exit 0; fi
moved=0
tmp=$(mktemp -d "$parent/.nexss-ops-link.XXXXXXXX")
cleanup() {
  status=$?
  trap - EXIT HUP INT TERM
	  rm -f -- "$tmp/link"
	  rmdir -- "$tmp" 2>/dev/null || true
	  if [ "$status" -ne 0 ] && [ "$moved" -eq 1 ] && [ ! -e "$public" ] && [ ! -L "$public" ] && [ -d "$backup" ] && [ ! -L "$backup" ]; then
	    mv -Tn -- "$backup" "$public" || status=1
	    if [ -e "$backup" ] || [ -L "$backup" ]; then status=1; fi
	  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
	if [ -d "$public" ] && [ ! -L "$public" ]; then
	  moved=1
	  mv -Tn -- "$public" "$backup"
	  [ ! -e "$public" ] && [ ! -L "$public" ] && [ -d "$backup" ] && [ ! -L "$backup" ] || exit 2
	fi
	ln -s -- "$target" "$tmp/link"
	mv -Tn -- "$tmp/link" "$public"
	[ ! -e "$tmp/link" ] && [ ! -L "$tmp/link" ] && [ -L "$public" ] && [ "$(readlink -- "$public")" = "$target" ] || exit 2
trap - EXIT HUP INT TERM
rmdir -- "$tmp"`
}

func restoreInitialPublicRootScript(root, publicRoot, target, backup string) string {
	return `set -eu; root=` + shellQuote(root) + `; public=` + shellQuote(publicRoot) + `; target=` + shellQuote(target) + `; backup=` + shellQuote(backup) + `
check_components() {
  candidate=$1
  case "$candidate" in /*) ;; *) exit 2 ;; esac
  rest=${candidate#/}
  current=
  while [ -n "$rest" ]; do
    component=${rest%%/*}
    if [ "$component" = "$rest" ]; then rest=; else rest=${rest#*/}; fi
    [ -n "$component" ] || continue
    current="$current/$component"
    [ ! -L "$current" ] || exit 2
  done
}
check_components "$root"
parent=${public%/*}
check_components "$parent"
[ -d "$parent" ] && [ ! -L "$parent" ] || exit 2
if [ -L "$public" ]; then
  [ "$(readlink -- "$public")" = "$target" ] || exit 2
  rm -- "$public"
elif [ -e "$public" ]; then
  [ -d "$public" ] && [ ! -L "$public" ] || exit 2
  [ ! -e "$backup" ] && [ ! -L "$backup" ] || exit 2
  exit 0
fi
	if [ -e "$backup" ] || [ -L "$backup" ]; then
	  [ -d "$backup" ] && [ ! -L "$backup" ] && [ ! -e "$public" ] && [ ! -L "$public" ] || exit 2
		mv -Tn -- "$backup" "$public"
		[ ! -e "$backup" ] && [ ! -L "$backup" ] || exit 2
	fi`
}

func validateReleasePublicDirectoryScript(releasePath, publicPath string) string {
	return `set -eu; release=` + shellQuote(releasePath) + `; public=` + shellQuote(publicPath) + `
[ -d "$release" ] && [ ! -L "$release" ] || exit 2
case "$public" in "$release"/*) ;; *) exit 2 ;; esac
relative=${public#"$release"/}
[ -n "$relative" ] || exit 2
current=$release
while [ -n "$relative" ]; do
  component=${relative%%/*}
  if [ "$component" = "$relative" ]; then relative=; else relative=${relative#*/}; fi
  [ -n "$component" ] || exit 2
  current="$current/$component"
  [ ! -L "$current" ] || exit 2
done
[ -d "$public" ]`
}

func recoverPublicRootScript(root, publicRoot, target, backup string, hadCurrent bool) string {
	current := "false"
	if hadCurrent {
		current = "true"
	}
	return `set -eu; root=` + shellQuote(root) + `; public=` + shellQuote(publicRoot) + `; target=` + shellQuote(target) + `; backup=` + shellQuote(backup) + `; had_current=` + current + `
check_components() {
  candidate=$1
  case "$candidate" in /*) ;; *) exit 2 ;; esac
  rest=${candidate#/}
  current_path=
  while [ -n "$rest" ]; do
    component=${rest%%/*}
    if [ "$component" = "$rest" ]; then rest=; else rest=${rest#*/}; fi
    [ -n "$component" ] || continue
    current_path="$current_path/$component"
    [ ! -L "$current_path" ] || exit 2
  done
}
check_components "$root"
parent=${public%/*}
check_components "$parent"
[ -d "$parent" ] && [ ! -L "$parent" ] || exit 2
if [ -L "$public" ]; then
  [ "$(readlink -- "$public")" = "$target" ] || exit 2
  if [ "$had_current" = true ]; then
    [ -d "$target" ] && [ ! -L "$target" ] || exit 2
    exit 0
  fi
  rm -- "$public"
elif [ -e "$public" ]; then
  [ -d "$public" ] && [ ! -L "$public" ] || exit 2
  exit 0
fi
if [ "$had_current" = true ]; then
  [ -d "$target" ] && [ ! -L "$target" ] || exit 2
  ln -s -- "$target" "$public"
	elif [ -e "$backup" ] || [ -L "$backup" ]; then
	  [ -d "$backup" ] && [ ! -L "$backup" ] && [ ! -e "$public" ] && [ ! -L "$public" ] || exit 2
	  mv -Tn -- "$backup" "$public"
	  [ ! -e "$backup" ] && [ ! -L "$backup" ] || exit 2
	fi`
}

func (driver *VPSReleaseDriver) validatePublicRoot(ctx context.Context, sshConfig VPSSSHConfig, runtime RuntimeSpec, binding VPSProjectTarget) error {
	publicRoot, target, backup, err := publicRootPaths(runtime, binding)
	if err != nil || publicRoot == "" {
		return err
	}
	return driver.runRemoteScript(ctx, sshConfig, validatePublicRootScript(binding.Root, publicRoot, target, backup), nil, nil)
}

func (driver *VPSReleaseDriver) ensurePublicRoot(ctx context.Context, sshConfig VPSSSHConfig, runtime RuntimeSpec, binding VPSProjectTarget) error {
	publicRoot, target, backup, err := publicRootPaths(runtime, binding)
	if err != nil || publicRoot == "" {
		return err
	}
	if err := driver.runRemoteScript(ctx, sshConfig, ensurePublicRootLinkScript(binding.Root, publicRoot, target, backup), nil, nil); err != nil {
		return fmt.Errorf("switch the external public root to the active release: %w", err)
	}
	return nil
}

func (driver *VPSReleaseDriver) validateReleasePublicDirectory(ctx context.Context, sshConfig VPSSSHConfig, releasePath, publicPath string) error {
	return driver.runRemoteScript(ctx, sshConfig, validateReleasePublicDirectoryScript(releasePath, publicPath), nil, nil)
}

func (driver *VPSReleaseDriver) recoverPublicRoot(ctx context.Context, sshConfig VPSSSHConfig, runtime RuntimeSpec, binding VPSProjectTarget, hadCurrent bool) error {
	publicRoot, target, backup, err := publicRootPaths(runtime, binding)
	if err != nil || publicRoot == "" {
		return err
	}
	if err := driver.runRemoteScript(ctx, sshConfig, recoverPublicRootScript(binding.Root, publicRoot, target, backup, hadCurrent), nil, nil); err != nil {
		return fmt.Errorf("recover the external public root: %w", err)
	}
	return nil
}
