package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicRootScriptsPreserveAndRestoreAnExistingDocumentRoot(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for generated-script checks")
	}
	base := t.TempDir()
	root := filepath.Join(base, "apps", "example")
	parent := filepath.Join(base, "htdocs")
	publicRoot := filepath.Join(parent, "public")
	backup := publicRoot + ".nexss-ops-backup"
	target := filepath.Join(root, "current", "public")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(publicRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(publicRoot, "index.html")
	if err := os.WriteFile(marker, []byte("existing-site"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(script string) error {
		t.Helper()
		return exec.Command(sh, "-c", script).Run()
	}
	if err := run(validatePublicRootScript(root, publicRoot, target, backup)); err != nil {
		t.Fatalf("valid initial public-root state was rejected: %v", err)
	}
	if err := run(ensurePublicRootLinkScript(root, publicRoot, target, backup)); err != nil {
		t.Fatalf("public-root link installation failed: %v", err)
	}
	info, err := os.Lstat(publicRoot)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("public root is not the expected symlink: info=%v err=%v", info, err)
	}
	if got, err := os.Readlink(publicRoot); err != nil || got != target {
		t.Fatalf("public-root target = %q, err=%v; want %q", got, err, target)
	}
	preserved, err := os.ReadFile(filepath.Join(backup, "index.html"))
	if err != nil || string(preserved) != "existing-site" {
		t.Fatalf("preserved original document root = %q, err=%v", preserved, err)
	}
	if err := run(restoreInitialPublicRootScript(root, publicRoot, target, backup)); err != nil {
		t.Fatalf("initial public-root recovery failed: %v", err)
	}
	info, err = os.Lstat(publicRoot)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("original public root was not restored: info=%v err=%v", info, err)
	}
	restored, err := os.ReadFile(marker)
	if err != nil || string(restored) != "existing-site" {
		t.Fatalf("restored original content = %q, err=%v", restored, err)
	}
	if _, err := os.Lstat(backup); !os.IsNotExist(err) {
		t.Fatalf("preservation backup remains after recovery: %v", err)
	}
}

func TestPublicRootValidationRejectsUnsafeDestinations(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for generated-script checks")
	}
	base := t.TempDir()
	root := filepath.Join(base, "apps", "example")
	parent := filepath.Join(base, "htdocs")
	publicRoot := filepath.Join(parent, "public")
	backup := publicRoot + ".nexss-ops-backup"
	target := filepath.Join(root, "current", "public")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		t.Helper()
		return exec.Command(sh, "-c", validatePublicRootScript(root, publicRoot, target, backup)).Run()
	}

	unexpected := filepath.Join(base, "unexpected")
	if err := os.Mkdir(unexpected, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(unexpected, publicRoot); err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil {
		t.Fatal("unexpected public-root symlink was accepted")
	}
	if got, err := os.Readlink(publicRoot); err != nil || got != unexpected {
		t.Fatalf("unsafe symlink was modified: target=%q err=%v", got, err)
	}
	if err := os.Remove(publicRoot); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(publicRoot, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil {
		t.Fatal("regular-file public root was accepted")
	}
	if err := os.Remove(publicRoot); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(publicRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil {
		t.Fatal("public-root backup collision was accepted")
	}
}

func TestPublicRootGeneratedScriptsAreValidShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for generated-script syntax checks")
	}
	root := "/srv/apps/demo"
	publicRoot := "/srv/htdocs/public"
	target := root + "/current/public"
	backup := publicRoot + ".nexss-ops-backup"
	for name, script := range map[string]string{
		"validate": validatePublicRootScript(root, publicRoot, target, backup),
		"ensure":   ensurePublicRootLinkScript(root, publicRoot, target, backup),
		"restore":  restoreInitialPublicRootScript(root, publicRoot, target, backup),
		"recover":  recoverPublicRootScript(root, publicRoot, target, backup, true),
		"release":  validateReleasePublicDirectoryScript(root+"/release", root+"/release/public"),
	} {
		t.Run(name, func(t *testing.T) {
			command := exec.Command(sh, "-n")
			command.Stdin = strings.NewReader(script)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated public-root script is invalid shell: %v: %s", err, output)
			}
		})
	}
}

func TestValidateReleasePublicDirectoryRequiresARealDirectory(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for generated-script checks")
	}
	base := t.TempDir()
	release := filepath.Join(base, "release")
	public := filepath.Join(release, "public")
	if err := os.MkdirAll(release, 0o700); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		t.Helper()
		return exec.Command(sh, "-c", validateReleasePublicDirectoryScript(release, public)).Run()
	}
	if err := run(); err == nil {
		t.Fatal("missing release public directory was accepted")
	}
	if err := os.WriteFile(public, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil {
		t.Fatal("regular file was accepted as the release public directory")
	}
	if err := os.Remove(public); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(public, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatalf("real release public directory was rejected: %v", err)
	}
}

func TestValidateReleasePublicDirectoryRejectsSymlinkedComponents(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for generated-script checks")
	}
	base := t.TempDir()
	release := filepath.Join(base, "release")
	external := filepath.Join(base, "external")
	if err := os.MkdirAll(filepath.Join(release, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(external, "public"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(release, "assets")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(release, "assets")); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}
	public := filepath.Join(release, "assets", "public")
	command := exec.Command(sh, "-c", validateReleasePublicDirectoryScript(release, public))
	if err := command.Run(); err == nil {
		t.Fatal("public directory reached through a symlinked release component was accepted")
	}
}

func TestRecoverPublicRootRestoresThePreviousServingState(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for generated-script checks")
	}
	base := t.TempDir()
	root := filepath.Join(base, "apps", "example")
	parent := filepath.Join(base, "htdocs")
	publicRoot := filepath.Join(parent, "public")
	backup := publicRoot + ".nexss-ops-backup"
	target := filepath.Join(root, "current", "public")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, publicRoot); err != nil {
		t.Fatal(err)
	}
	run := func(hadCurrent bool) error {
		t.Helper()
		return exec.Command(sh, "-c", recoverPublicRootScript(root, publicRoot, target, backup, hadCurrent)).Run()
	}
	if err := run(true); err != nil {
		t.Fatalf("existing active public-root symlink was not preserved: %v", err)
	}
	if err := os.Remove(publicRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(backup, "legacy.html")
	if err := os.WriteFile(marker, []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(true); err != nil {
		t.Fatalf("missing active public-root link was not recovered: %v", err)
	}
	if got, err := os.Readlink(publicRoot); err != nil || got != target {
		t.Fatalf("recovered active public root = %q, err=%v; want %q", got, err, target)
	}
	if contents, err := os.ReadFile(marker); err != nil || string(contents) != "legacy" {
		t.Fatalf("recovery damaged the preserved original document root: %q, %v", contents, err)
	}
	if err := os.Remove(publicRoot); err != nil {
		t.Fatal(err)
	}
	if err := run(false); err != nil {
		t.Fatalf("initial activation recovery did not restore the original document root: %v", err)
	}
	if contents, err := os.ReadFile(filepath.Join(publicRoot, "legacy.html")); err != nil || string(contents) != "legacy" {
		t.Fatalf("initial recovery did not restore the preserved directory: %q, %v", contents, err)
	}
}

func TestPublicRootScriptsDoNotReplaceConcurrentDestinations(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for generated-script checks")
	}
	for _, operation := range []string{"ensure", "recover"} {
		t.Run(operation, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "apps", "example")
			parent := filepath.Join(base, "htdocs")
			publicRoot := filepath.Join(parent, "public")
			backup := publicRoot + ".nexss-ops-backup"
			target := filepath.Join(root, "current", "public")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			if operation == "recover" {
				if err := os.Mkdir(backup, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(backup, "legacy.html"), []byte("preserved"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			injected := "mv() { last=; for arg do last=$arg; done; if [ \"$last\" = " + shellQuote(publicRoot) + " ] && [ ! -e \"$last\" ] && [ ! -L \"$last\" ]; then printf 'concurrent-owner' > \"$last\"; fi; command mv \"$@\"; }\n"
			script := ensurePublicRootLinkScript(root, publicRoot, target, backup)
			if operation == "recover" {
				script = recoverPublicRootScript(root, publicRoot, target, backup, false)
			}
			if err := exec.Command(sh, "-c", injected+script).Run(); err == nil {
				t.Fatal("operation succeeded after another process occupied the public-root path")
			}
			contents, err := os.ReadFile(publicRoot)
			if err != nil || string(contents) != "concurrent-owner" {
				t.Fatalf("concurrent public-root file = %q, err=%v; want it preserved", contents, err)
			}
			if operation == "recover" {
				contents, err := os.ReadFile(filepath.Join(backup, "legacy.html"))
				if err != nil || string(contents) != "preserved" {
					t.Fatalf("original public-root backup = %q, err=%v; want it preserved", contents, err)
				}
			}
		})
	}
}
