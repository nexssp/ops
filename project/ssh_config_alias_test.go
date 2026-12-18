package project

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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
	choices, err := listOpenSSHConfigAliasChoicesAt([]string{mainConfig})
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasChoicesAt() error = %v", err)
	}
	choiceAliases := make([]string, 0, len(choices))
	for _, choice := range choices {
		choiceAliases = append(choiceAliases, choice.alias)
	}
	if fmt.Sprint(choiceAliases) != fmt.Sprint(want) {
		t.Fatalf("choice aliases = %v, want all literal aliases %v", choiceAliases, want)
	}
}

func TestListOpenSSHConfigAliasChoicesAtRetainsRepeatedHostVariants(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config")
	config := "Host vps1.nexss\n    User nexss-ksef\n    IdentityFile c:\\Users\\operator\\.ssh\\id_rsa_ksef\n\n" +
		"Host vps1.nexss\n    User nexss-boost\n    IdentityFile c:\\Users\\operator\\.ssh\\id_rsa_boost\n"
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	choices, err := listOpenSSHConfigAliasChoicesAt([]string{configPath})
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasChoicesAt() error = %v", err)
	}
	if len(choices) != 2 {
		t.Fatalf("choices = %+v, want both repeated Host blocks", choices)
	}
	want := map[string]string{
		"nexss-ksef":  `c:\Users\operator\.ssh\id_rsa_ksef`,
		"nexss-boost": `c:\Users\operator\.ssh\id_rsa_boost`,
	}
	for _, choice := range choices {
		if choice.alias != "vps1.nexss" || choice.selectorSHA256 == "" || len(choice.identityFiles) != 1 || choice.identityFiles[0] != want[choice.user] {
			t.Errorf("choice = %+v, want distinct User and intact Windows IdentityFile path", choice)
		}
	}
}

func TestListOpenSSHConfigAliasChoicesAtProcessesRepeatedIncludePerHostBlock(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "config")
	sharedPath := filepath.Join(configDir, "shared.conf")
	if err := os.WriteFile(configPath, []byte("Host vps1.nexss\n  HostName 203.0.113.10\n  Include shared.conf\n"+
		"Host vps1.nexss\n  HostName 198.51.100.20\n  Include shared.conf\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sharedPath, []byte("User deploy\nIdentityFile /keys/shared\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	choices, err := listOpenSSHConfigAliasChoicesAt([]string{configPath})
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasChoicesAt() error = %v", err)
	}
	if len(choices) != 2 {
		t.Fatalf("choices = %+v, want both repeated Host profiles", choices)
	}
	for _, choice := range choices {
		if choice.user != "deploy" || !slices.Equal(choice.identityFiles, []string{"/keys/shared"}) {
			t.Errorf("repeated Include was not composed into Host profile %s: %+v", choice.hostname, choice)
		}
	}
}

func TestResolveComposedSSHProfileUsesMatchingGlobalWildcardAndSelectedBlock(t *testing.T) {
	requireUnixSSHTest(t)
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH executable is unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	configPath := filepath.Join(home, "config")
	config := "Host *\n  IdentityFile /keys/global\n  PreferredAuthentications publickey\n  SendEnv LANG\n" +
		"Host *.nexss\n  Port 2200\n  IdentityFile /keys/wildcard\n  CertificateFile /certs/wildcard\n  IdentityAgent none\n  IdentitiesOnly yes\n  SendEnv LC_*\n" +
		"Host vps1.nexss\n  HostName 203.0.113.10\n  User first-user\n  IdentityFile /keys/first\n  CertificateFile /certs/first\n" +
		"Host vps1.nexss\n  HostName 198.51.100.20\n  User second-user\n  IdentityFile ~/.ssh/selected\n  CertificateFile /certs/second\n  PreferredAuthentications keyboard-interactive\n  PubkeyAcceptedAlgorithms ssh-ed25519,rsa-sha2-512\n  SendEnv PROFILE_*\n"
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	choices, err := listOpenSSHConfigAliasChoicesAt([]string{configPath})
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasChoicesAt() error = %v", err)
	}
	var selected *openSSHConfigAliasChoice
	for index := range choices {
		if choices[index].alias == "vps1.nexss" && choices[index].hostname == "198.51.100.20" {
			selected = &choices[index]
			break
		}
	}
	if selected == nil {
		t.Fatalf("selected repeated Host variant was not listed: %+v", choices)
	}
	if !slices.Equal(selected.identityFiles, []string{"/keys/global", "/keys/wildcard", "~/.ssh/selected"}) {
		t.Fatalf("composed identity files = %v, want global, wildcard, and only selected-block keys", selected.identityFiles)
	}
	if !slices.Equal(selected.certificateFiles, []string{"/certs/wildcard", "/certs/second"}) {
		t.Fatalf("composed certificate files = %v, want wildcard and selected-block certificates", selected.certificateFiles)
	}
	if selected.user != "second-user" || selected.port != 2200 || selected.identityAgent != "none" || !selected.identitiesOnly {
		t.Fatalf("composed destination/auth profile = %+v, want second-user on wildcard port with selected agent/identity policy", selected)
	}
	resolved, err := resolveComposedOpenSSHConfigAliasChoice(context.Background(), *selected, sshPath)
	if err != nil {
		t.Fatalf("resolveComposedOpenSSHConfigAliasChoice() error = %v", err)
	}
	if resolved.hostname != "198.51.100.20" || resolved.user != "second-user" || resolved.port != 2200 {
		t.Fatalf("OpenSSH-resolved destination = %s@%s:%d, want second-user@198.51.100.20:2200", resolved.user, resolved.hostname, resolved.port)
	}
	wantKeys := []string{"/keys/global", "/keys/wildcard", "~/.ssh/selected"}
	if !slices.Equal(resolved.identityFiles, wantKeys) {
		t.Fatalf("OpenSSH-resolved identity files = %v, want %v", resolved.identityFiles, wantKeys)
	}
	if !slices.Equal(resolved.certificateFiles, []string{"/certs/wildcard", "/certs/second"}) {
		t.Fatalf("OpenSSH-resolved certificate files = %v", resolved.certificateFiles)
	}
	if resolved.identityAgent != "none" || !resolved.identitiesOnly {
		t.Fatalf("OpenSSH-resolved agent/identity policy = %q / %v", resolved.identityAgent, resolved.identitiesOnly)
	}
	if resolved.openSSHOptions["preferredauthentications"] != "publickey" {
		t.Fatalf("first applicable authentication preference = %q, want global publickey", resolved.openSSHOptions["preferredauthentications"])
	}
	if resolved.openSSHOptions["pubkeyacceptedalgorithms"] != "ssh-ed25519,rsa-sha2-512" {
		t.Fatalf("selected public-key algorithms = %q", resolved.openSSHOptions["pubkeyacceptedalgorithms"])
	}
	if resolved.openSSHOptions["sendenv"] != "LANG LC_* PROFILE_*" {
		t.Fatalf("composed SendEnv patterns = %q", resolved.openSSHOptions["sendenv"])
	}
}

func TestFormatOpenSSHConfigAliasChoiceShowsDisplayFieldsAndDisabledKeys(t *testing.T) {
	choice := openSSHConfigAliasChoice{alias: "vps1.nexss"}
	resolved := resolvedOpenSSHConfig{
		hostname:   "198.51.100.20",
		user:       "deploy",
		port:       2200,
		allOptions: map[string][]string{"identityfile": {"none"}},
	}
	choice.certificateFilesSet = true
	choice.certificateFilesReset = true
	choice.openSSHOptions = map[string]string{"passwordauthentication": "no", "preferredauthentications": "publickey"}
	resolved.openSSHOptions = map[string]string{"ciphers": "OpenSSH-default-cipher-list"}
	label := formatOpenSSHConfigAliasChoice(choice, resolved)
	for _, want := range []string{"host=198.51.100.20", "user=deploy", "port=2200", "keys=none (IdentityFile none)", "certs=none (CertificateFile none)", "passwordauthentication=no", "preferredauthentications=publickey"} {
		if !strings.Contains(label, want) {
			t.Errorf("SSH selection label %q is missing %q", label, want)
		}
	}
	if strings.Contains(label, "destination=") || strings.Contains(label, "deploy@198.51.100.20:2200") {
		t.Fatalf("SSH selection label looks like a shell destination: %q", label)
	}
	if strings.Contains(label, "ciphers=") {
		t.Fatalf("SSH selection label includes default options instead of explicit profile details: %q", label)
	}
}

func TestComposeOpenSSHConfigAliasSettingsHonorsIdentityFileNoneReset(t *testing.T) {
	requireUnixSSHTest(t)
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH executable is unavailable")
	}
	configPath := filepath.Join(t.TempDir(), "config")
	config := "Host *.nexss\n  IdentityFile /keys/wildcard\n  CertificateFile /certs/wildcard\n" +
		"Host vps1.nexss\n  HostName target.example\n  User reset-user\n  IdentityFile none\n  IdentityFile /keys/selected\n  CertificateFile none\n  CertificateFile /certs/selected\n" +
		"Host vps1.nexss\n  HostName other.example\n  User other-user\n  IdentityFile /keys/other\n  CertificateFile /certs/other\n"
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	choices, err := listOpenSSHConfigAliasChoicesAt([]string{configPath})
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasChoicesAt() error = %v", err)
	}
	if len(choices) != 2 {
		t.Fatalf("choices = %+v, want two repeated-block profiles", choices)
	}
	for _, choice := range choices {
		if choice.user != "reset-user" {
			continue
		}
		if !slices.Equal(choice.identityFiles, []string{"/keys/selected"}) || !choice.identityFilesReset {
			t.Fatalf("IdentityFile none did not reset wildcard identities: %+v", choice)
		}
		if !slices.Equal(choice.certificateFiles, []string{"/certs/selected"}) || !choice.certificateFilesReset {
			t.Fatalf("CertificateFile none did not reset wildcard certificates: %+v", choice)
		}
		resolved, err := resolveComposedOpenSSHConfigAliasChoice(context.Background(), choice, sshPath)
		if err != nil {
			t.Fatalf("resolveComposedOpenSSHConfigAliasChoice() error = %v", err)
		}
		if !slices.Equal(resolved.identityFiles, []string{"/keys/selected"}) || !slices.Equal(resolved.certificateFiles, []string{"/certs/selected"}) {
			t.Fatalf("OpenSSH none-reset result retained earlier identities/certificates: %+v", resolved)
		}
		return
	}
	t.Fatalf("reset profile not found: %+v", choices)
}

func TestConfigureTargetSSHSelectsAndPinsRepeatedHostVariant(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser nexss-ksef\nport 22\nidentityfile /keys/ksef\nidentityfile /keys/boost\nidentityagent none\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	home, sshPath, _ := setUpAliasTestEnvironment(t, fixture)
	config := "Host vps1.nexss\n  HostName 192.0.2.10\n  User nexss-ksef\n  IdentityFile /keys/ksef\n\n" +
		"Host vps1.nexss\n  HostName 192.0.2.10\n  User nexss-boost\n  IdentityFile /keys/boost\n"
	sshConfigPath := filepath.Join(home, ".ssh", "config")
	if err := os.WriteFile(sshConfigPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	choice := sshAliasVariantChoice(t, "vps1.nexss", "nexss-boost")
	ui := &fakeSetupUI{interactive: true, selects: []int{choice}}
	pinned, selected, err := configureTargetSSH(context.Background(), ui, VPSSSHConfig{}, true)
	if err != nil {
		t.Fatalf("configureTargetSSH() error = %v", err)
	}
	if !selected || pinned.HostAlias != "vps1.nexss" || pinned.User != "nexss-boost" || !slices.Equal(pinned.IdentityFiles, []string{"/keys/boost"}) {
		t.Fatalf("selected SSH target = %+v, want nexss-boost with only /keys/boost", pinned)
	}
	menu := strings.Join(ui.menus, "\n")
	if !strings.Contains(menu, "host=192.0.2.10") || !strings.Contains(menu, "port=22") {
		t.Errorf("SSH profile selection menu missing separate host and port display fields: %s", menu)
	}
	if err := verifyOpenSSHConfigPin(context.Background(), pinned, sshPath); err != nil {
		t.Fatalf("verifyOpenSSHConfigPin(unchanged selected variant) error = %v", err)
	}

	pinnedPath, err := writePinnedOpenSSHConfig(pinned)
	if err != nil {
		t.Fatalf("writePinnedOpenSSHConfig() error = %v", err)
	}
	defer os.Remove(pinnedPath)
	contents, err := os.ReadFile(pinnedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), `User "nexss-boost"`) || !strings.Contains(string(contents), `IdentityFile "/keys/boost"`) || strings.Contains(string(contents), `IdentityFile "/keys/ksef"`) {
		t.Fatalf("pinned config did not isolate the selected account/key: %s", contents)
	}

	changed := strings.Replace(config, "User nexss-boost", "User nexss-boost-new", 1)
	if err := os.WriteFile(sshConfigPath, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyOpenSSHConfigPin(context.Background(), pinned, sshPath); err == nil || !strings.Contains(err.Error(), "changed since this target was saved") {
		t.Fatalf("verifyOpenSSHConfigPin(changed selected variant) error = %v, want stale pin rejection", err)
	}
}

func TestConfigureTargetSSHRejectsRepeatedVariantChangedWhileMenuOpen(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser nexss-ksef\nport 22\nidentityfile /keys/ksef\nidentityagent none\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	home, _, _ := setUpAliasTestEnvironment(t, fixture)
	config := "Host vps1.nexss\n  HostName 203.0.113.10\n  User nexss-ksef\n  IdentityFile /keys/ksef\n\n" +
		"Host vps1.nexss\n  HostName 198.51.100.20\n  User nexss-boost\n  IdentityFile /keys/boost\n"
	sshConfigPath := filepath.Join(home, ".ssh", "config")
	if err := os.WriteFile(sshConfigPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	choice := sshAliasVariantChoice(t, "vps1.nexss", "nexss-boost")
	changed := strings.Replace(config, "HostName 198.51.100.20", "HostName 198.51.100.21", 1)
	ui := &configMutatingSetupUI{
		fakeSetupUI: &fakeSetupUI{interactive: true, selects: []int{choice}},
		configPath:  sshConfigPath,
		config:      changed,
	}
	if _, selected, err := configureTargetSSH(context.Background(), ui, VPSSSHConfig{}, true); err == nil || !strings.Contains(err.Error(), "changed while its profile choices were displayed") {
		t.Fatalf("configureTargetSSH() = selected %t, error %v; want stale repeated-block rejection", selected, err)
	}
}

func TestConfigureTargetSSHShowsAndPinsDifferentHostAndPortVariants(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser deploy\nport 22\nidentityfile /keys/default\nidentityagent none\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	home, sshPath, _ := setUpAliasTestEnvironment(t, fixture)
	config := "Host vps1.nexss\n  HostName 203.0.113.10\n  User deploy\n  Port 2222\n  IdentityFile /keys/old\n  PreferredAuthentications publickey\n\n" +
		"Host vps1.nexss\n  HostName 198.51.100.20\n  User deploy\n  Port 2200\n  IdentityFile /keys/new\n  PreferredAuthentications keyboard-interactive\n"
	sshConfigPath := filepath.Join(home, ".ssh", "config")
	if err := os.WriteFile(sshConfigPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	choice := sshAliasDestinationChoice(t, "vps1.nexss", "198.51.100.20", 2200)
	ui := &fakeSetupUI{interactive: true, selects: []int{choice}}
	pinned, selected, err := configureTargetSSH(context.Background(), ui, VPSSSHConfig{}, true)
	if err != nil {
		t.Fatalf("configureTargetSSH() error = %v", err)
	}
	if !selected || pinned.Host != "198.51.100.20" || pinned.Port != 2200 || pinned.User != "deploy" || !slices.Equal(pinned.IdentityFiles, []string{"/keys/new"}) {
		t.Fatalf("selected SSH target = %+v, want deploy@198.51.100.20:2200 with /keys/new", pinned)
	}
	menu := strings.Join(ui.menus, "\n")
	for _, want := range []string{"host=203.0.113.10", "port=2222", "host=198.51.100.20", "port=2200", "keys=/keys/old", "keys=/keys/new", "preferredauthentications=publickey", "preferredauthentications=keyboard-interactive"} {
		if !strings.Contains(menu, want) {
			t.Errorf("SSH profile selection menu missing %q: %s", want, menu)
		}
	}
	if pinned.OpenSSHOptions["preferredauthentications"] != "keyboard-interactive" {
		t.Fatalf("selected authentication settings = %v, want keyboard-interactive", pinned.OpenSSHOptions)
	}
	if err := verifyOpenSSHConfigPin(context.Background(), pinned, sshPath); err != nil {
		t.Fatalf("verifyOpenSSHConfigPin(unchanged destination variant) error = %v", err)
	}
	changed := strings.Replace(config, "HostName 198.51.100.20", "HostName 198.51.100.21", 1)
	if err := os.WriteFile(sshConfigPath, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyOpenSSHConfigPin(context.Background(), pinned, sshPath); err == nil || !strings.Contains(err.Error(), "changed since this target was saved") {
		t.Fatalf("verifyOpenSSHConfigPin(changed destination variant) error = %v, want stale pin rejection", err)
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

func TestListOpenSSHConfigAliasChoicesRejectsConditionalMatch(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config")
	config := "Host demo-edge\n  HostName target.example\nMatch user deploy\n  IdentityAgent none\n"
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := listOpenSSHConfigAliasChoicesAt([]string{configPath}); err == nil || !strings.Contains(err.Error(), "conditional Match block") {
		t.Fatalf("listOpenSSHConfigAliasChoicesAt() error = %v, want actionable conditional Match rejection", err)
	}
}

func TestUnsupportedSSHConfigDirectivesIncludeGlobalAndMatchingPatterns(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config")
	config := "BindAddress 192.0.2.10\nProxyCommand ssh -W %h:%p gateway.example\nProxyJump gateway.example\nHostKeyAlias gateway-key\n" +
		"Host *.nexss\n  ProxyUseFdpass yes\nHost prod.nexss\n  AddressFamily inet\nHost unrelated\n  BindInterface eth0\n"
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := unsupportedSSHConfigDirectivesForAlias([]string{configPath}, "prod.nexss")
	if err != nil {
		t.Fatalf("unsupportedSSHConfigDirectivesForAlias() error = %v", err)
	}
	want := []string{"addressfamily", "bindaddress", "hostkeyalias", "proxycommand", "proxyjump", "proxyusefdpass"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("unsupported directives = %v, want %v", got, want)
	}
	choices, err := listOpenSSHConfigAliasChoicesAt([]string{configPath})
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasChoicesAt() error = %v", err)
	}
	var prodChoice *openSSHConfigAliasChoice
	for index := range choices {
		if choices[index].alias == "prod.nexss" {
			prodChoice = &choices[index]
			break
		}
	}
	wantChoiceDirectives := []string{"bindaddress", "proxyusefdpass", "addressfamily"}
	if prodChoice == nil || !slices.Equal(prodChoice.unsupportedDirectives, wantChoiceDirectives) {
		t.Fatalf("choices = %+v, want prod.nexss to show only unsupported directives from matching blocks", choices)
	}
	if _, err := resolveComposedOpenSSHConfigAliasChoice(context.Background(), *prodChoice, "unused-ssh"); err == nil {
		t.Fatal("resolveComposedOpenSSHConfigAliasChoice() silently dropped unsupported matching directives")
	} else {
		for _, directive := range wantChoiceDirectives {
			if !strings.Contains(strings.ToLower(err.Error()), directive) {
				t.Errorf("unsupported settings error %q does not identify %q", err, directive)
			}
		}
	}
}

func TestComposedSSHAlternativesRejectUnsupportedDirectivesOnlyWhenSelected(t *testing.T) {
	requireUnixSSHTest(t)
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH executable is unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	configPath := filepath.Join(home, "config")
	config := "Host vps1.nexss\n  HostName safe.example\n  User deploy\n\n" +
		"Host vps1.nexss\n  HostName blocked.example\n  User deploy\n  BindAddress 192.0.2.88\n"
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	choices, err := listOpenSSHConfigAliasChoicesAt([]string{configPath})
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasChoicesAt() error = %v", err)
	}
	var safeChoice, blockedChoice *openSSHConfigAliasChoice
	for index := range choices {
		switch choices[index].hostname {
		case "safe.example":
			safeChoice = &choices[index]
		case "blocked.example":
			blockedChoice = &choices[index]
		}
	}
	if safeChoice == nil || blockedChoice == nil {
		t.Fatalf("repeated Host alternatives = %+v, want safe and blocked profiles", choices)
	}
	if len(safeChoice.unsupportedDirectives) != 0 || !slices.Contains(blockedChoice.unsupportedDirectives, "bindaddress") {
		t.Fatalf("unsupported directives leaked between alternatives: safe=%v blocked=%v", safeChoice.unsupportedDirectives, blockedChoice.unsupportedDirectives)
	}
	if _, err := resolveComposedOpenSSHConfigAliasChoice(context.Background(), *blockedChoice, sshPath); err == nil || !strings.Contains(strings.ToLower(err.Error()), "bindaddress") {
		t.Fatalf("blocked alternative resolution error = %v, want BindAddress rejection", err)
	}
	resolved, err := resolveComposedOpenSSHConfigAliasChoice(context.Background(), *safeChoice, sshPath)
	if err != nil {
		t.Fatalf("safe alternative was rejected with its unsupported sibling present: %v", err)
	}
	if resolved.hostname != "safe.example" {
		t.Fatalf("safe alternative resolved hostname = %q, want safe.example", resolved.hostname)
	}
}

func TestUnsupportedOpenSSHEffectiveOptionsAreDetectedAgainstBaseline(t *testing.T) {
	resolved := resolvedOpenSSHConfig{allOptions: map[string][]string{
		"hostname":      {"target.example"},
		"user":          {"deploy"},
		"port":          {"22"},
		"ciphers":       {"aes128-ctr"},
		"addressfamily": {"inet"},
	}}
	baseline := resolvedOpenSSHConfig{allOptions: map[string][]string{
		"hostname": {"different-default.example"},
		"user":     {"other"},
		"port":     {"2222"},
		"ciphers":  {"aes256-ctr"},
	}}
	got := unsupportedOpenSSHEffectiveOptions(resolved, baseline)
	if fmt.Sprint(got) != "[addressfamily]" {
		t.Fatalf("unsupported effective options = %v, want [addressfamily]", got)
	}
	if err := unsupportedOpenSSHSettingsError(got); err == nil || !strings.Contains(strings.ToLower(err.Error()), "addressfamily") || !strings.Contains(err.Error(), "explicit host, user, and port") {
		t.Fatalf("unsupported settings error = %v, want the exact option and remediation", err)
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
		"sendenv":                      "LANG LC_*",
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
	configContents, err := os.ReadFile(pinnedPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range pinnedOpenSSHPolicyOptions {
		name := strings.ToLower(option.name)
		values := resolved.allOptions[name]
		if len(values) == 0 {
			if !strings.Contains(string(configContents), fmt.Sprintf("  %s %s\n", option.name, option.value)) {
				t.Errorf("generated config missing forced SSH option %s %s", option.name, option.value)
			}
			continue
		}
		if len(values) != 1 || !openSSHOptionValuesEqual(strings.Join(values, " "), option.value) {
			t.Errorf("effective forced SSH option %s = %v, want %s", option.name, values, option.value)
		}
	}
}

func TestSavedAliasProfileRejectsNewUnsupportedDirective(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser deploy\nport 2222\nidentityfile /keys/deploy\nidentityagent none\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	home, sshPath, _ := setUpAliasTestEnvironment(t, fixture)
	configPath := filepath.Join(home, ".ssh", "config")
	if err := os.WriteFile(configPath, []byte("Host prod-edge\n  HostName 192.0.2.10\n  User deploy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveOpenSSHConfigAlias(context.Background(), "prod-edge", sshPath)
	if err != nil {
		t.Fatalf("resolveOpenSSHConfigAlias() error = %v", err)
	}
	pinned := pinOpenSSHConfigAlias(VPSSSHConfig{}, "prod-edge", resolved)
	if err := os.WriteFile(configPath, []byte("Host prod-edge\n  HostName 192.0.2.10\n  User deploy\n  BindAddress 192.0.2.20\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = verifyOpenSSHConfigPin(context.Background(), pinned, sshPath)
	if err == nil || !strings.Contains(err.Error(), "BindAddress") {
		t.Fatalf("verifyOpenSSHConfigPin() error = %v, want stale pin rejection naming BindAddress", err)
	}
}

func TestConfigureTargetSSHResolvesAndPinsConcreteAlias(t *testing.T) {
	requireUnixSSHTest(t)
	fixture := "hostname 192.0.2.10\nuser deploy\nport 2222\nidentityfile /home/operator/.ssh/id_ed25519\ncertificatefile none\nidentityagent /run/user/1000/ssh-agent.sock\nidentitiesonly yes\nproxycommand none\nproxyjump none\n"
	home, sshPath, _ := setUpAliasTestEnvironment(t, fixture)
	configPath := filepath.Join(home, ".ssh", "config")
	profileConfig := "Host prod-edge\n  HostName 192.0.2.10\n  User deploy\n  Port 2222\n  IdentityFile /home/operator/.ssh/id_ed25519\n  CertificateFile none\n  IdentityAgent /run/user/1000/ssh-agent.sock\n  IdentitiesOnly yes\n"
	if err := os.WriteFile(configPath, []byte(profileConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	ui := &fakeSetupUI{interactive: true, selects: []int{sshAliasChoice(t, "prod-edge")}}

	config, selected, err := configureTargetSSH(context.Background(), ui, VPSSSHConfig{}, true)
	if err != nil {
		t.Fatalf("configureTargetSSH() error = %v", err)
	}
	if !selected {
		t.Fatal("configureTargetSSH() returned no selection")
	}
	if len(ui.menus) == 0 || !strings.Contains(ui.menus[0], "host=192.0.2.10 | user=deploy | port=2222") {
		t.Fatalf("SSH profile chooser did not show the resolved destination: %v", ui.menus)
	}
	if !strings.Contains(ui.menus[0], "Endpoint details are display-only") {
		t.Fatalf("SSH profile chooser did not label target details as display-only: %v", ui.menus)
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
	choices, err := listOpenSSHConfigAliasChoices()
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasChoices() error = %v", err)
	}
	var selectedChoice *openSSHConfigAliasChoice
	for index := range choices {
		if choices[index].alias == "prod-edge" {
			selectedChoice = &choices[index]
			break
		}
	}
	if selectedChoice == nil {
		t.Fatalf("prod-edge profile disappeared after selection: %+v", choices)
	}
	resolved, err := resolveOpenSSHConfigAliasChoice(context.Background(), *selectedChoice, sshPath)
	if err != nil {
		t.Fatalf("resolveOpenSSHConfigAliasChoice() error = %v", err)
	}
	if config.ConfigSHA256 != resolved.fingerprint {
		t.Fatalf("saved config fingerprint = %q, want resolved SHA-256 %q", config.ConfigSHA256, resolved.fingerprint)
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
	invocation := strings.SplitN(text, "\n--PINNED-CONFIG--\n", 2)[0]
	if !strings.Contains(invocation, "\nprod-edge\nsh -c 'set -eu") {
		t.Fatalf("SSH invocation did not pass bare alias prod-edge before the remote command: %s", invocation)
	}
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
	home, _, _ := setUpAliasTestEnvironment(t, fixture)
	configPath := filepath.Join(home, ".ssh", "config")
	profileConfig := "Host prod-edge\n  " + strings.ReplaceAll(strings.TrimSpace(fixture), "\n", "\n  ") + "\n"
	if err := os.WriteFile(configPath, []byte(profileConfig), 0o600); err != nil {
		t.Fatal(err)
	}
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
	if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{EditSSH: true}, cancelUI); err != nil {
		t.Fatalf("RunTargetSetup(cancel edit) error = %v", err)
	}
	afterCancel, err := os.ReadFile(profilesPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterCancel) != string(beforeCancel) {
		t.Fatal("canceling alias edit changed the saved target profile")
	}

	changedProfileConfig := strings.Replace(profileConfig, "192.0.2.10", "198.51.100.40", 1)
	if err := os.WriteFile(configPath, []byte(changedProfileConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	editUI := &fakeSetupUI{interactive: true, selects: []int{1, sshAliasChoice(t, "prod-edge"), 1}, prompts: []string{"", "", "", "", ""}}
	if err := RunTargetSetupWithOptions(context.Background(), project, profilesPath, TargetSetupOptions{EditSSH: true}, editUI); err != nil {
		t.Fatalf("RunTargetSetup(edit) error = %v", err)
	}
	editMessages := strings.Join(editUI.messages, "\n")
	if !strings.Contains(editMessages, "192.0.2.10") || !strings.Contains(editMessages, "198.51.100.40") || !strings.Contains(editMessages, "not redirected") {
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
	realSSHPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH executable is unavailable")
	}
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
		"if [ \"${1:-}\" = \"-G\" ]; then previous=; config=; for argument in \"$@\"; do if [ \"$previous\" = \"-F\" ]; then config=$argument; break; fi; previous=$argument; done; case \"$config\" in */.nexss-ops-ssh-resolve-*.conf) exec \"$REAL_SSH_PATH\" \"$@\";; esac; /bin/cat \"$SSH_G_FIXTURE\"; exit 0; fi\n" +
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
	t.Setenv("REAL_SSH_PATH", realSSHPath)
	return home, sshPath, fixturePath
}

type configMutatingSetupUI struct {
	*fakeSetupUI
	configPath string
	config     string
}

func (ui *configMutatingSetupUI) Select(title string, options []string) (int, error) {
	choice, err := ui.fakeSetupUI.Select(title, options)
	if err != nil {
		return choice, err
	}
	if err := os.WriteFile(ui.configPath, []byte(ui.config), 0o600); err != nil {
		return 0, err
	}
	return choice, nil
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

func sshAliasVariantChoice(t *testing.T, alias, user string) int {
	t.Helper()
	choices, err := listOpenSSHConfigAliasChoices()
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasChoices() error = %v", err)
	}
	for index, choice := range choices {
		if choice.alias == alias && choice.user == user {
			return index + 1
		}
	}
	t.Fatalf("test SSH alias variant %q for user %q was not discovered in %+v", alias, user, choices)
	return 0
}

func sshAliasDestinationChoice(t *testing.T, alias, hostname string, port int) int {
	t.Helper()
	choices, err := listOpenSSHConfigAliasChoices()
	if err != nil {
		t.Fatalf("listOpenSSHConfigAliasChoices() error = %v", err)
	}
	for index, choice := range choices {
		if choice.alias == alias && choice.hostname == hostname && choice.port == port {
			return index + 1
		}
	}
	t.Fatalf("test SSH alias variant %q for %s:%d was not discovered in %+v", alias, hostname, port, choices)
	return 0
}
