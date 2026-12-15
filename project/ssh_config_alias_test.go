package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestListOpenSSHConfigAliasesAtFollowsIncludeAndFiltersPatterns(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sshDir := filepath.Join(home, ".ssh")
	includeDir := filepath.Join(sshDir, "conf.d")
	if err := os.MkdirAll(filepath.Join(includeDir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	mainConfig := filepath.Join(sshDir, "config")
	if err := os.WriteFile(mainConfig, []byte("Include conf.d/*.conf\nHost direct-edge !blocked-edge *.wildcard\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(includeDir, "10-prod.conf"), []byte("Host prod-edge prod_backup\nInclude nested/*.conf\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(includeDir, "nested", "20-test.conf"), []byte("Host staging-edge\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	aliases, err := listOpenSSHConfigAliasesAt([]string{mainConfig})
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasesAt() error = %v", err)
	}
	want := []string{"direct-edge", "prod-edge", "prod_backup", "staging-edge"}
	if fmt.Sprint(aliases) != fmt.Sprint(want) {
		t.Fatalf("aliases = %v, want %v", aliases, want)
	}
}

func TestResolveOpenSSHConfigAliasRejectsMatchExecBeforeInvokingSSH(t *testing.T) {
	requireUnixSSHTest(t)
	realSSHPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH executable is unavailable")
	}

	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	includeDir := filepath.Join(sshDir, "conf.d")
	if err := os.MkdirAll(includeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(sshDir, "config")
	if err := os.WriteFile(configPath, []byte("Include conf.d/*.conf\nHost demo\n  HostName 192.0.2.77\n  User deploy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	commandMarker := filepath.Join(home, "match-exec-ran")
	includedConfig := filepath.Join(includeDir, "10-command.conf")
	matchExec := fmt.Sprintf("Match !exec %q\n  User ignored\n", "printf ran > "+commandMarker)
	if err := os.WriteFile(includedConfig, []byte(matchExec), 0o600); err != nil {
		t.Fatal(err)
	}
	sshInvocationMarker := filepath.Join(home, "ssh-invoked")
	sshWrapper := filepath.Join(home, "ssh-wrapper")
	wrapperScript := "#!/bin/sh\n: > \"$SSH_WRAPPER_MARKER\"\nexec \"$REAL_SSH_PATH\" \"$@\"\n"
	if err := os.WriteFile(sshWrapper, []byte(wrapperScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SSH_WRAPPER_MARKER", sshInvocationMarker)
	t.Setenv("REAL_SSH_PATH", realSSHPath)

	if _, err := resolveOpenSSHConfigAlias(context.Background(), "demo", sshWrapper); err == nil || !strings.Contains(err.Error(), "Match exec") {
		t.Fatalf("resolveOpenSSHConfigAlias() error = %v, want Match exec rejection", err)
	} else if !strings.Contains(err.Error(), includedConfig) {
		t.Fatalf("Match exec rejection did not identify the recursively included config: %v", err)
	}
	for name, path := range map[string]string{"SSH invocation": sshInvocationMarker, "Match exec command": commandMarker} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s ran before alias resolution was rejected; marker stat error = %v", name, err)
		}
	}
}

func TestOpenSSHMatchExecDetectionHandlesQuotedNegatedAndArgumentForms(t *testing.T) {
	for _, test := range []struct {
		line string
		want bool
	}{
		{line: `Match !exec "printf marker"`, want: true},
		{line: `Match EXEC="printf marker"`, want: true},
		{line: `Match user "exec" host target`, want: false},
		{line: `Match !host exec final`, want: false},
	} {
		words, err := splitOpenSSHConfigWords(test.line)
		if err != nil {
			t.Fatalf("splitOpenSSHConfigWords(%q) error = %v", test.line, err)
		}
		got, err := openSSHMatchContainsExec(words[1:])
		if err != nil {
			t.Fatalf("openSSHMatchContainsExec(%q) error = %v", test.line, err)
		}
		if got != test.want {
			t.Errorf("openSSHMatchContainsExec(%q) = %v, want %v", test.line, got, test.want)
		}
	}
}

func TestParseResolvedOpenSSHConfigRejectsProxyRouting(t *testing.T) {
	output := []byte("hostname target.example\nuser deploy\nport 2222\nproxyjump gateway.example\n")
	if _, err := parseResolvedOpenSSHConfig(output); err == nil || !strings.Contains(err.Error(), "ProxyCommand and ProxyJump are not supported") {
		t.Fatalf("parseResolvedOpenSSHConfig() error = %v, want actionable proxy rejection", err)
	}
}

func TestParseResolvedOpenSSHConfigRejectsHostKeyAlias(t *testing.T) {
	output := []byte("hostname target.example\nuser deploy\nport 2222\nhostkeyalias none\n")
	if _, err := parseResolvedOpenSSHConfig(output); err == nil || !strings.Contains(err.Error(), "HostKeyAlias is not supported") {
		t.Fatalf("parseResolvedOpenSSHConfig() error = %v, want actionable HostKeyAlias rejection", err)
	}
}

func TestParseResolvedOpenSSHConfigRetainsAuthenticationAndAlgorithmSettings(t *testing.T) {
	output := []byte("hostname target.example\nuser deploy\nport 2222\npubkeyauthentication false\npreferredauthentications keyboard-interactive\npubkeyacceptedalgorithms ssh-ed25519,rsa-sha2-512\nhostkeyalgorithms ssh-ed25519,ssh-rsa\npkcs11provider /usr/lib/opensc-pkcs11.so\n")
	resolved, err := parseResolvedOpenSSHConfig(output)
	if err != nil {
		t.Fatalf("parseResolvedOpenSSHConfig() error = %v", err)
	}
	want := map[string]string{
		"pubkeyauthentication":     "false",
		"preferredauthentications": "keyboard-interactive",
		"pubkeyacceptedalgorithms": "ssh-ed25519,rsa-sha2-512",
		"hostkeyalgorithms":        "ssh-ed25519,ssh-rsa",
		"pkcs11provider":           "/usr/lib/opensc-pkcs11.so",
	}
	if !maps.Equal(resolved.openSSHOptions, want) {
		t.Fatalf("resolved OpenSSH options = %v, want %v", resolved.openSSHOptions, want)
	}
}

func TestValidatePinnedOpenSSHOptionsRejectsUnsafeValues(t *testing.T) {
	for _, options := range []map[string]string{
		{"proxycommand": "sh -c true"},
		{"pubkeyauthentication": "sometimes"},
		{"requiredrsasize": "0"},
		{"ciphers": "aes128-ctr\nProxyCommand evil"},
		{"pkcs11provider": "/usr/lib/opensc-pkcs11.so\nProxyCommand evil"},
	} {
		if err := validatePinnedOpenSSHOptions(options); err == nil {
			t.Errorf("validatePinnedOpenSSHOptions(%v) unexpectedly succeeded", options)
		}
	}
}

func TestVPSSSHConfigRoundTripsPinnedOpenSSHOptions(t *testing.T) {
	config := VPSSSHConfig{
		Host:         "target.example",
		User:         "deploy",
		Port:         2222,
		HostAlias:    "prod-edge",
		ConfigSHA256: strings.Repeat("a", 64),
		OpenSSHOptions: map[string]string{
			"pubkeyauthentication":     "false",
			"preferredauthentications": "keyboard-interactive",
			"pubkeyacceptedalgorithms": "ssh-ed25519,rsa-sha2-512",
			"hostkeyalgorithms":        "ssh-ed25519,ssh-rsa",
		},
	}
	encoded, err := yaml.Marshal(config)
	if err != nil {
		t.Fatalf("yaml.Marshal() error = %v", err)
	}
	var decoded VPSSSHConfig
	if err := yaml.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("yaml.Unmarshal() error = %v", err)
	}
	if !maps.Equal(decoded.OpenSSHOptions, config.OpenSSHOptions) {
		t.Fatalf("round-tripped OpenSSH options = %v, want %v", decoded.OpenSSHOptions, config.OpenSSHOptions)
	}
}

func TestPinnedOpenSSHConfigRoundTripsAuthenticationAndAlgorithmSettings(t *testing.T) {
	requireUnixSSHTest(t)
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH executable is unavailable")
	}
	t.Setenv("HOME", t.TempDir())
	options := map[string]string{
		"casignaturealgorithms":        "ssh-ed25519,rsa-sha2-512",
		"ciphers":                      "aes128-ctr,aes256-ctr",
		"gssapiauthentication":         "no",
		"gssapidelegatecredentials":    "yes",
		"gssapikeyexchange":            "no",
		"gssapikexalgorithms":          "gss-group14-sha256-",
		"hostbasedacceptedalgorithms":  "ssh-ed25519",
		"hostbasedauthentication":      "yes",
		"hostkeyalgorithms":            "ssh-ed25519,ssh-rsa",
		"kbdinteractiveauthentication": "no",
		"kexalgorithms":                "curve25519-sha256,diffie-hellman-group14-sha256",
		"macs":                         "hmac-sha2-256,hmac-sha2-512",
		"passwordauthentication":       "no",
		"preferredauthentications":     "keyboard-interactive",
		"pubkeyacceptedalgorithms":     "ssh-ed25519,rsa-sha2-512",
		"pubkeyauthentication":         "false",
		"pkcs11provider":               "/usr/lib/opensc modules/pkcs11.so",
		"requiredrsasize":              "2048",
		"securitykeyprovider":          "internal",
	}
	config := VPSSSHConfig{
		Host:           "target.example",
		User:           "deploy",
		Port:           2222,
		HostAlias:      "prod-edge",
		ConfigSHA256:   strings.Repeat("a", 64),
		OpenSSHOptions: options,
	}
	pinnedPath, err := writePinnedOpenSSHConfig(config)
	if err != nil {
		t.Fatalf("writePinnedOpenSSHConfig() error = %v", err)
	}
	defer os.Remove(pinnedPath)

	output, err := exec.Command(sshPath, "-G", "-F", pinnedPath, "prod-edge").Output()
	if err != nil {
		t.Fatalf("ssh -G on pinned config error = %v", err)
	}
	resolved, err := parseResolvedOpenSSHConfig(output)
	if err != nil {
		t.Fatalf("parseResolvedOpenSSHConfig(pinned config) error = %v", err)
	}
	if !maps.Equal(resolved.openSSHOptions, options) {
		t.Fatalf("effective pinned SSH options = %v, want %v", resolved.openSSHOptions, options)
	}
}

func TestConfigureTargetSSHResolvesAndPinsConcreteAlias(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser deploy\nport 2222\nidentityfile /home/operator/.ssh/id_ed25519\ncertificatefile none\nidentityagent /run/user/1000/ssh-agent.sock\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	_, sshPath, fixturePath := setUpAliasTestEnvironment(t, fixture)
	ui := &fakeSetupUI{interactive: true, selects: []int{sshAliasChoice(t, "prod-edge")}}

	config, selected, err := configureTargetSSH(context.Background(), ui, VPSSSHConfig{}, true)
	if err != nil {
		t.Fatalf("configureTargetSSH() error = %v", err)
	}
	if !selected {
		t.Fatal("configureTargetSSH() returned no selection")
	}
	if config.HostAlias != "prod-edge" || config.Host != "192.0.2.10" || config.User != "deploy" || config.Port != 2222 {
		t.Fatalf("pinned target = %+v, want prod-edge resolving to deploy@192.0.2.10:2222", config)
	}
	if config.ConfigSHA256 == "" || config.IdentityFile != "" || len(config.IdentityFiles) != 1 || config.IdentityFiles[0] != "/home/operator/.ssh/id_ed25519" || config.IdentityAgent != "/run/user/1000/ssh-agent.sock" || !config.IdentitiesOnly {
		t.Fatalf("pinned identity references = %+v", config)
	}
	if err := config.Validate(); err != nil {
		t.Fatalf("pinned alias profile validation error = %v", err)
	}
	output, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(output)
	if got, want := config.ConfigSHA256, hex.EncodeToString(digest[:]); got != want {
		t.Fatalf("saved config fingerprint = %q, want SHA-256 %q", got, want)
	}
	if err := verifyOpenSSHConfigPin(context.Background(), config, sshPath); err != nil {
		t.Fatalf("verifyOpenSSHConfigPin(unchanged) error = %v", err)
	}

	pinnedPath, err := writePinnedOpenSSHConfig(config)
	if err != nil {
		t.Fatalf("writePinnedOpenSSHConfig() error = %v", err)
	}
	defer os.Remove(pinnedPath)
	contents, err := os.ReadFile(pinnedPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(contents), "PRIVATE KEY") {
		t.Fatal("pinned SSH config exposed key contents")
	}
	for _, want := range []string{"Host prod-edge", `HostName "192.0.2.10"`, `User "deploy"`, "Port 2222"} {
		if !strings.Contains(string(contents), want) {
			t.Errorf("pinned config missing %q: %s", want, contents)
		}
	}
}

func TestSSHRejectsChangedAliasBeforeLaunchingConnection(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser deploy\nport 2222\nidentityfile /home/operator/.ssh/id_ed25519\nidentityagent none\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	_, sshPath, fixturePath := setUpAliasTestEnvironment(t, fixture)
	resolved, err := resolveOpenSSHConfigAlias(context.Background(), "prod-edge", sshPath)
	if err != nil {
		t.Fatalf("resolveOpenSSHConfigAlias() error = %v", err)
	}
	config := pinOpenSSHConfigAlias(VPSSSHConfig{}, "prod-edge", resolved)
	changed := strings.Replace(fixture, "192.0.2.10", "198.51.100.40", 1)
	if err := os.WriteFile(fixturePath, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	capturePath := filepath.Join(t.TempDir(), "ssh-invocation.txt")
	t.Setenv("SSH_CAPTURE", capturePath)
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	if _, err := driver.ssh(context.Background(), config, "true", nil, nil, false); err == nil || !strings.Contains(err.Error(), "changed since this target was saved") {
		t.Fatalf("ssh() error = %v, want changed-alias rejection", err)
	}
	if _, err := os.Stat(capturePath); !os.IsNotExist(err) {
		t.Fatalf("SSH connection was launched after alias change; capture stat error = %v", err)
	}
}

func TestHostKeyTrustRejectsChangedAliasBeforeScanning(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser deploy\nport 2222\nidentityfile /home/operator/.ssh/id_ed25519\nidentityagent none\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	_, sshPath, fixturePath := setUpAliasTestEnvironment(t, fixture)
	resolved, err := resolveOpenSSHConfigAlias(context.Background(), "prod-edge", sshPath)
	if err != nil {
		t.Fatalf("resolveOpenSSHConfigAlias() error = %v", err)
	}
	config := pinOpenSSHConfigAlias(VPSSSHConfig{}, "prod-edge", resolved)
	changed := strings.Replace(fixture, "192.0.2.10", "198.51.100.40", 1)
	if err := os.WriteFile(fixturePath, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	scanMarker := filepath.Join(t.TempDir(), "ssh-keyscan-ran")
	scannerPath := filepath.Join(t.TempDir(), "ssh-keyscan")
	script := "#!/bin/sh\n: > \"$SCAN_MARKER\"\nexit 0\n"
	if err := os.WriteFile(scannerPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SCAN_MARKER", scanMarker)
	ui := &fakeSetupUI{interactive: true}
	if err := RunTrustHostKey(context.Background(), config, scannerPath, ui); err == nil || !strings.Contains(err.Error(), "changed since this target was saved") {
		t.Fatalf("RunTrustHostKey() error = %v, want changed-alias rejection", err)
	}
	if _, err := os.Stat(scanMarker); !os.IsNotExist(err) {
		t.Fatalf("ssh-keyscan ran after alias change; marker stat error = %v", err)
	}
}

func TestAliasSSHInvocationUsesPinnedConfigAndStrictHostVerification(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser deploy\nport 2222\nidentityfile /home/operator/.ssh/id_ed25519\nidentityagent none\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	_, sshPath, _ := setUpAliasTestEnvironment(t, fixture)
	resolved, err := resolveOpenSSHConfigAlias(context.Background(), "prod-edge", sshPath)
	if err != nil {
		t.Fatalf("resolveOpenSSHConfigAlias() error = %v", err)
	}
	config := pinOpenSSHConfigAlias(VPSSSHConfig{}, "prod-edge", resolved)
	capturePath := filepath.Join(t.TempDir(), "ssh-invocation.txt")
	t.Setenv("SSH_CAPTURE", capturePath)
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	if _, err := driver.ssh(context.Background(), config, "true", nil, nil, false); err != nil {
		t.Fatalf("ssh() error = %v", err)
	}
	captured, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(captured)
	for _, want := range []string{"-F\n", "StrictHostKeyChecking=yes", "GlobalKnownHostsFile=none", "prod-edge", `HostName "192.0.2.10"`, `User "deploy"`, "Port 2222"} {
		if !strings.Contains(text, want) {
			t.Errorf("SSH invocation missing %q: %s", want, text)
		}
	}
	if strings.Contains(text, "HostKeyAlias") {
		t.Fatal("pinned SSH config must use the resolved host for host-key lookup")
	}
}

func TestAliasSSHStreamingInvocationUsesPinnedConfig(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser deploy\nport 2222\nidentityfile /home/operator/.ssh/id_ed25519\nidentityagent none\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	_, sshPath, _ := setUpAliasTestEnvironment(t, fixture)
	resolved, err := resolveOpenSSHConfigAlias(context.Background(), "prod-edge", sshPath)
	if err != nil {
		t.Fatalf("resolveOpenSSHConfigAlias() error = %v", err)
	}
	config := pinOpenSSHConfigAlias(VPSSSHConfig{}, "prod-edge", resolved)
	capturePath := filepath.Join(t.TempDir(), "ssh-stream-invocation.txt")
	t.Setenv("SSH_CAPTURE", capturePath)
	var output strings.Builder
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	if err := driver.sshToWriter(context.Background(), config, "true", &output, 1024); err != nil {
		t.Fatalf("sshToWriter() error = %v", err)
	}
	captured, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(captured)
	for _, want := range []string{"-F\n", "StrictHostKeyChecking=yes", "GlobalKnownHostsFile=none", "prod-edge", `HostName "192.0.2.10"`} {
		if !strings.Contains(text, want) {
			t.Errorf("streaming SSH invocation missing %q: %s", want, text)
		}
	}
}

func TestRunTargetSetupSavesEditsAndCancelsAliasPinWithoutRedirectingRelease(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser deploy\nport 2222\nidentityfile /home/operator/.ssh/id_ed25519\nidentityagent none\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	home, _, fixturePath := setUpAliasTestEnvironment(t, fixture)
	knownHosts := filepath.Join(home, ".ssh", "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("192.0.2.10 ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	project := testProjectContext(t, minimalTargetSetupManifest())
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")

	createUI := &fakeSetupUI{interactive: true, selects: []int{sshAliasChoice(t, "prod-edge"), 1}, prompts: []string{"", "", "", ""}}
	if err := RunTargetSetup(context.Background(), project, profilesPath, createUI); err != nil {
		t.Fatalf("RunTargetSetup(create) error = %v", err)
	}
	loaded, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatal(err)
	}
	profileName := project.Manifest.OPS.Deployment.Profile
	oldProfile := loaded.Profiles[profileName]
	oldProfile.profileName = profileName
	binding := oldProfile.Projects[project.Manifest.Project.Name]
	if oldProfile.SSH.HostAlias != "prod-edge" || oldProfile.SSH.Host != "192.0.2.10" || !isSHA256Digest(oldProfile.SSH.ConfigSHA256) {
		t.Fatalf("saved alias profile = %+v", oldProfile.SSH)
	}
	oldTargetFingerprint, err := releaseTargetFingerprint(project, oldProfile, binding)
	if err != nil {
		t.Fatalf("releaseTargetFingerprint(old) error = %v", err)
	}

	beforeCancel, err := os.ReadFile(profilesPath)
	if err != nil {
		t.Fatal(err)
	}
	cancelUI := &fakeSetupUI{interactive: true, selects: []int{1, 0}}
	if err := RunTargetSetup(context.Background(), project, profilesPath, cancelUI); err != nil {
		t.Fatalf("RunTargetSetup(cancel edit) error = %v", err)
	}
	afterCancel, err := os.ReadFile(profilesPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterCancel) != string(beforeCancel) {
		t.Fatal("canceling alias edit changed the saved target profile")
	}

	changedFixture := strings.Replace(fixture, "192.0.2.10", "198.51.100.40", 1)
	if err := os.WriteFile(fixturePath, []byte(changedFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	editUI := &fakeSetupUI{interactive: true, selects: []int{1, sshAliasChoice(t, "prod-edge"), 1}, prompts: []string{"", "", "", "", ""}}
	if err := RunTargetSetup(context.Background(), project, profilesPath, editUI); err != nil {
		t.Fatalf("RunTargetSetup(edit) error = %v", err)
	}
	editMessages := strings.Join(editUI.messages, "\n")
	if !strings.Contains(editMessages, "192.0.2.10") || !strings.Contains(editMessages, "198.51.100.40") || !strings.Contains(editMessages, "will not be redirected") {
		t.Fatalf("changed alias edit did not warn about the old and new target pins: %s", editMessages)
	}
	updated, err := LoadTargetProfiles(profilesPath)
	if err != nil {
		t.Fatal(err)
	}
	newProfile := updated.Profiles[profileName]
	newProfile.profileName = profileName
	if newProfile.SSH.Host != "198.51.100.40" || newProfile.SSH.ConfigSHA256 == oldProfile.SSH.ConfigSHA256 {
		t.Fatalf("edited profile did not save the newly reviewed target pin: %+v", newProfile.SSH)
	}
	newFingerprint, err := releaseTargetFingerprint(project, newProfile, newProfile.Projects[project.Manifest.Project.Name])
	if err != nil {
		t.Fatalf("releaseTargetFingerprint(new) error = %v", err)
	}
	if oldTargetFingerprint == newFingerprint {
		t.Fatal("alias target edit did not change the release target binding")
	}
}

func TestRunTargetSetupAliasSelectionCancelDoesNotCreateProfile(t *testing.T) {
	requireUnixSSHTest(t)
	_, _, _ = setUpAliasTestEnvironment(t, "hostname 192.0.2.10\nuser deploy\nport 2222\n")
	project := testProjectContext(t, minimalTargetSetupManifest())
	profilesPath := filepath.Join(t.TempDir(), "private", "targets.yml")
	ui := &fakeSetupUI{interactive: true, selects: []int{0}}
	if err := RunTargetSetup(context.Background(), project, profilesPath, ui); err != nil {
		t.Fatalf("RunTargetSetup(cancel alias selection) error = %v", err)
	}
	if _, err := os.Stat(profilesPath); !os.IsNotExist(err) {
		t.Fatalf("profile file stat error = %v, want no file after selection cancel", err)
	}
}

func setUpAliasTestEnvironment(t *testing.T, fixture string) (string, string, string) {
	t.Helper()
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte("Host prod-edge\n  HostName configured.example\n  User configured-user\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixturePath := filepath.Join(home, "ssh-g-output.txt")
	if err := os.WriteFile(fixturePath, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	sshPath := filepath.Join(binDir, "ssh")
	script := "#!/bin/sh\n" +
		"if [ \"${1:-}\" = \"-G\" ]; then /bin/cat \"$SSH_G_FIXTURE\"; exit 0; fi\n" +
		"if [ -n \"${SSH_CAPTURE:-}\" ]; then printf '%s\\n' \"$@\" > \"$SSH_CAPTURE\"; fi\n" +
		"previous=; config=; for argument in \"$@\"; do if [ \"$previous\" = \"-F\" ]; then config=$argument; break; fi; previous=$argument; done\n" +
		"if [ -n \"$config\" ] && [ -n \"${SSH_CAPTURE:-}\" ]; then printf '\\n--PINNED-CONFIG--\\n' >> \"$SSH_CAPTURE\"; /bin/cat \"$config\" >> \"$SSH_CAPTURE\"; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(sshPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", binDir)
	t.Setenv("SSH_G_FIXTURE", fixturePath)
	return home, sshPath, fixturePath
}

func requireUnixSSHTest(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX fake OpenSSH executable")
	}
}

func sshAliasChoice(t *testing.T, alias string) int {
	t.Helper()
	aliases, err := listOpenSSHConfigAliases()
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliases() error = %v", err)
	}
	for index, candidate := range aliases {
		if candidate == alias {
			return index + 1
		}
	}
	t.Fatalf("test SSH alias %q was not discovered in %v", alias, aliases)
	return 0
}
