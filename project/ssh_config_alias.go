package project

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	sshConfigResolveTimeout = 10 * time.Second
	sshConfigOutputLimit    = 1 << 20
	sshConfigFileLimit      = 1 << 20
	sshConfigIncludeLimit   = 256
	sshConfigIncludeDepth   = 16
)

var concreteSSHHostAliasPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

type resolvedOpenSSHConfig struct {
	hostname         string
	user             string
	port             int
	identityFiles    []string
	certificateFiles []string
	identityAgent    string
	identitiesOnly   bool
	openSSHOptions   map[string]string
	fingerprint      string
}

// pinnedOpenSSHConfigOptionNames carries only effective authentication and
// algorithm settings; OPS writes transport and host-key safety options itself.
var pinnedOpenSSHConfigOptionNames = map[string]string{
	"casignaturealgorithms":        "CASignatureAlgorithms",
	"ciphers":                      "Ciphers",
	"gssapiauthentication":         "GSSAPIAuthentication",
	"gssapidelegatecredentials":    "GSSAPIDelegateCredentials",
	"gssapikeyexchange":            "GSSAPIKeyExchange",
	"gssapikexalgorithms":          "GSSAPIKexAlgorithms",
	"hostbasedacceptedalgorithms":  "HostbasedAcceptedAlgorithms",
	"hostbasedauthentication":      "HostbasedAuthentication",
	"hostkeyalgorithms":            "HostKeyAlgorithms",
	"kbdinteractiveauthentication": "KbdInteractiveAuthentication",
	"kexalgorithms":                "KexAlgorithms",
	"macs":                         "MACs",
	"passwordauthentication":       "PasswordAuthentication",
	"pkcs11provider":               "PKCS11Provider",
	"preferredauthentications":     "PreferredAuthentications",
	"pubkeyacceptedalgorithms":     "PubkeyAcceptedAlgorithms",
	"pubkeyauthentication":         "PubkeyAuthentication",
	"requiredrsasize":              "RequiredRSASize",
	"securitykeyprovider":          "SecurityKeyProvider",
}

var pinnedOpenSSHBooleanOptions = map[string]struct{}{
	"gssapiauthentication":         {},
	"gssapidelegatecredentials":    {},
	"gssapikeyexchange":            {},
	"hostbasedauthentication":      {},
	"kbdinteractiveauthentication": {},
	"passwordauthentication":       {},
	"pubkeyauthentication":         {},
}

func validatePinnedOpenSSHOptions(options map[string]string) error {
	for name, value := range options {
		if _, supported := pinnedOpenSSHConfigOptionNames[name]; !supported {
			return fmt.Errorf("unsupported pinned OpenSSH option")
		}
		if strings.TrimSpace(value) == "" || hasControlCharacters(value) {
			return fmt.Errorf("pinned OpenSSH option value is empty or contains control characters")
		}
		if _, isBoolean := pinnedOpenSSHBooleanOptions[name]; isBoolean {
			if _, err := parseOpenSSHBoolean(value); err != nil {
				return fmt.Errorf("pinned OpenSSH boolean option is invalid")
			}
		}
		if name == "requiredrsasize" {
			size, err := strconv.Atoi(value)
			if err != nil || size < 1 {
				return fmt.Errorf("pinned RequiredRSASize must be a positive integer")
			}
		}
	}
	return nil
}

func parseOpenSSHBoolean(value string) (bool, error) {
	switch strings.ToLower(value) {
	case "yes", "true":
		return true, nil
	case "no", "false":
		return false, nil
	default:
		return false, fmt.Errorf("invalid OpenSSH boolean")
	}
}

type boundedSSHConfigOutput struct {
	data     []byte
	exceeded bool
}

func (output *boundedSSHConfigOutput) Write(data []byte) (int, error) {
	if len(output.data)+len(data) > sshConfigOutputLimit {
		output.exceeded = true
		remaining := sshConfigOutputLimit - len(output.data)
		if remaining > 0 {
			output.data = append(output.data, data[:remaining]...)
		}
		return len(data), nil
	}
	output.data = append(output.data, data...)
	return len(data), nil
}

// listOpenSSHConfigAliases discovers only literal Host names. OpenSSH itself
// remains the authority for resolving their effective settings.
func listOpenSSHConfigAliases() ([]string, error) {
	paths, err := defaultOpenSSHConfigPaths()
	if err != nil {
		return nil, err
	}
	return listOpenSSHConfigAliasesAt(paths)
}

func defaultOpenSSHConfigPaths() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return nil, fmt.Errorf("resolve the user home directory for SSH config aliases")
	}
	paths := []string{filepath.Join(home, ".ssh", "config")}
	if runtime.GOOS == "windows" {
		if programData := strings.TrimSpace(os.Getenv("ProgramData")); programData != "" {
			paths = append(paths, filepath.Join(programData, "ssh", "ssh_config"))
		}
	} else {
		paths = append(paths, "/etc/ssh/ssh_config")
	}
	return paths, nil
}

func listOpenSSHConfigAliasesAt(paths []string) ([]string, error) {
	aliases := make(map[string]struct{})
	visited := make(map[string]struct{})
	filesRead := 0
	for _, path := range paths {
		if err := readOpenSSHConfigAliases(path, 0, visited, aliases, &filesRead); err != nil {
			return nil, err
		}
	}
	result := make([]string, 0, len(aliases))
	for alias := range aliases {
		result = append(result, alias)
	}
	sort.Strings(result)
	return result, nil
}

func readOpenSSHConfigAliases(configPath string, depth int, visited, aliases map[string]struct{}, filesRead *int) error {
	if depth > sshConfigIncludeDepth {
		return fmt.Errorf("SSH config Include nesting exceeds the safety limit")
	}
	absolute, err := filepath.Abs(configPath)
	if err != nil {
		return fmt.Errorf("resolve SSH config Include path")
	}
	resolvedPath, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("resolve SSH config Include file")
	}
	resolvedPath = filepath.Clean(resolvedPath)
	if _, exists := visited[resolvedPath]; exists {
		return nil
	}
	visited[resolvedPath] = struct{}{}
	*filesRead++
	if *filesRead > sshConfigIncludeLimit {
		return fmt.Errorf("SSH config includes exceed the file-count safety limit")
	}
	info, err := os.Stat(resolvedPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > sshConfigFileLimit {
		return fmt.Errorf("SSH config Include file is unavailable, not regular, or too large")
	}
	data, err := os.ReadFile(resolvedPath)
	if err != nil {
		return fmt.Errorf("read SSH config Include file")
	}
	defer clear(data)

	processLine := func(line string) error {
		words, err := splitOpenSSHConfigWords(stripOpenSSHConfigComment(line))
		if err != nil {
			return fmt.Errorf("parse SSH config Include file")
		}
		if len(words) == 0 {
			return nil
		}
		switch strings.ToLower(words[0]) {
		case "host":
			for _, pattern := range words[1:] {
				if concreteSSHHostAliasPattern.MatchString(pattern) {
					aliases[pattern] = struct{}{}
				}
			}
		case "include":
			for _, includePattern := range words[1:] {
				matches, err := expandSSHIncludePattern(includePattern, filepath.Dir(resolvedPath))
				if err != nil {
					return err
				}
				for _, match := range matches {
					if err := readOpenSSHConfigAliases(match, depth+1, visited, aliases, filesRead); err != nil {
						return err
					}
				}
			}
		case "match":
			containsExec, err := openSSHMatchContainsExec(words[1:])
			if err != nil {
				return fmt.Errorf("SSH config %q has an unsupported Match criterion; refusing to invoke ssh -G: %w", resolvedPath, err)
			}
			if containsExec {
				return fmt.Errorf("SSH config %q contains a Match exec criterion; refusing to invoke ssh -G because it can execute configured commands", resolvedPath)
			}
		}
		return nil
	}

	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 1024), sshConfigFileLimit)
	var logicalLine strings.Builder
	for scanner.Scan() {
		line := stripOpenSSHConfigComment(scanner.Text())
		line, continued := removeOpenSSHConfigContinuation(line)
		logicalLine.WriteString(line)
		if continued {
			continue
		}
		if err := processLine(logicalLine.String()); err != nil {
			return err
		}
		logicalLine.Reset()
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read SSH config Include file")
	}
	if logicalLine.Len() > 0 {
		if err := processLine(logicalLine.String()); err != nil {
			return err
		}
	}
	return nil
}

func expandSSHIncludePattern(pattern, baseDirectory string) ([]string, error) {
	if strings.TrimSpace(pattern) == "" || hasControlCharacters(pattern) || strings.Contains(pattern, "%") {
		return nil, fmt.Errorf("SSH config Include uses an unsupported path or token; use a literal path or glob")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve the user home directory for SSH config Include")
	}
	if pattern == "~" {
		pattern = home
	} else if strings.HasPrefix(pattern, "~/") {
		pattern = filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(pattern, "~/")))
	} else if strings.HasPrefix(pattern, "~") {
		return nil, fmt.Errorf("SSH config Include does not support a named-user tilde path")
	} else if !filepath.IsAbs(pattern) {
		pattern = filepath.Join(baseDirectory, pattern)
	}
	matches, err := filepath.Glob(filepath.Clean(pattern))
	if err != nil {
		return nil, fmt.Errorf("expand SSH config Include glob")
	}
	if len(matches) > sshConfigIncludeLimit {
		return nil, fmt.Errorf("SSH config Include glob exceeds the file-count safety limit")
	}
	sort.Strings(matches)
	return matches, nil
}

func stripOpenSSHConfigComment(line string) string {
	var quote rune
	escaped := false
	for index, char := range line {
		if escaped {
			escaped = false
			continue
		}
		if char == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if char == quote {
				quote = 0
			}
			continue
		}
		if char == '\'' || char == '"' {
			quote = char
			continue
		}
		if char == '#' {
			return line[:index]
		}
	}
	return line
}

func splitOpenSSHConfigWords(line string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote rune
	escaped, started := false, false
	flush := func() {
		if started {
			words = append(words, word.String())
			word.Reset()
			started = false
		}
	}
	for _, char := range line {
		if escaped {
			word.WriteRune(char)
			escaped, started = false, true
			continue
		}
		if char == '\\' && quote != '\'' {
			escaped, started = true, true
			continue
		}
		if quote != 0 {
			if char == quote {
				quote = 0
			} else {
				word.WriteRune(char)
			}
			started = true
			continue
		}
		if char == '\'' || char == '"' {
			quote, started = char, true
			continue
		}
		if char == ' ' || char == '\t' || char == '\r' {
			flush()
			continue
		}
		word.WriteRune(char)
		started = true
	}
	if escaped || quote != 0 {
		return nil, fmt.Errorf("unterminated escape or quote")
	}
	flush()
	return words, nil
}

func removeOpenSSHConfigContinuation(line string) (string, bool) {
	trimmed := strings.TrimRight(line, " \t\r")
	backslashes := 0
	for index := len(trimmed) - 1; index >= 0 && trimmed[index] == '\\'; index-- {
		backslashes++
	}
	if backslashes%2 == 1 {
		return trimmed[:len(trimmed)-1], true
	}
	return line, false
}

func openSSHMatchContainsExec(criteria []string) (bool, error) {
	if len(criteria) == 0 {
		return false, fmt.Errorf("Match directive has no criteria")
	}
	for index := 0; index < len(criteria); {
		criterion := strings.ToLower(criteria[index])
		if strings.HasPrefix(criterion, "!") {
			criterion = strings.TrimPrefix(criterion, "!")
		}
		name, _, hasInlineValue := strings.Cut(criterion, "=")
		if name == "exec" {
			return true, nil
		}
		if hasInlineValue {
			index++
			continue
		}
		switch name {
		case "all", "canonical", "final":
			index++
		case "host", "localaddress", "localnetwork", "localport", "localuser", "originalhost", "rdomain", "remoteaddress", "remoteport", "tagged", "user":
			if index+1 >= len(criteria) {
				return false, fmt.Errorf("Match criterion %q has no value", name)
			}
			index += 2
		default:
			return false, fmt.Errorf("unknown Match criterion %q", criteria[index])
		}
	}
	return false, nil
}

func ensureOpenSSHConfigSafeForResolution() error {
	paths, err := defaultOpenSSHConfigPaths()
	if err != nil {
		return err
	}
	if _, err := listOpenSSHConfigAliasesAt(paths); err != nil {
		return fmt.Errorf("inspect user and system OpenSSH config before invoking ssh -G: %w", err)
	}
	return nil
}

func resolveOpenSSHConfigAlias(ctx context.Context, alias, sshPath string) (resolvedOpenSSHConfig, error) {
	if !concreteSSHHostAliasPattern.MatchString(alias) {
		return resolvedOpenSSHConfig{}, fmt.Errorf("SSH config alias must be a concrete host name")
	}
	if sshPath == "" {
		sshPath = "ssh"
	}
	if err := ensureOpenSSHConfigSafeForResolution(); err != nil {
		return resolvedOpenSSHConfig{}, fmt.Errorf("resolve SSH alias %q safely: %w", alias, err)
	}
	resolveContext, cancel := context.WithTimeout(ctx, sshConfigResolveTimeout)
	defer cancel()
	command := exec.CommandContext(resolveContext, sshPath, "-G", alias)
	var output boundedSSHConfigOutput
	command.Stdout = &output
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		clear(output.data)
		if resolveContext.Err() != nil {
			return resolvedOpenSSHConfig{}, fmt.Errorf("resolving SSH config alias %q with ssh -G timed out or was canceled", alias)
		}
		return resolvedOpenSSHConfig{}, fmt.Errorf("OpenSSH could not resolve config alias %q with ssh -G", alias)
	}
	if output.exceeded {
		clear(output.data)
		return resolvedOpenSSHConfig{}, fmt.Errorf("OpenSSH config output for alias %q exceeds the safety limit", alias)
	}
	resolved, err := parseResolvedOpenSSHConfig(output.data)
	if err != nil {
		clear(output.data)
		return resolvedOpenSSHConfig{}, fmt.Errorf("OpenSSH config alias %q is invalid: %w", alias, err)
	}
	digest := sha256.Sum256(output.data)
	resolved.fingerprint = hex.EncodeToString(digest[:])
	clear(output.data)
	return resolved, nil
}

func parseResolvedOpenSSHConfig(output []byte) (resolvedOpenSSHConfig, error) {
	var resolved resolvedOpenSSHConfig
	var hostname, user, portText, proxyCommand, proxyJump, hostKeyAlias string
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, found := strings.Cut(line, " ")
		if !found {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.ToLower(key) {
		case "hostname":
			hostname = value
		case "user":
			user = value
		case "port":
			portText = value
		case "identityfile":
			if value != "" && !strings.EqualFold(value, "none") {
				resolved.identityFiles = append(resolved.identityFiles, value)
			}
		case "certificatefile":
			if value != "" && !strings.EqualFold(value, "none") {
				resolved.certificateFiles = append(resolved.certificateFiles, value)
			}
		case "identityagent":
			resolved.identityAgent = value
		case "identitiesonly":
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				if value == "yes" {
					parsed = true
				} else if value != "no" {
					return resolvedOpenSSHConfig{}, fmt.Errorf("IdentitiesOnly must be yes or no")
				}
			}
			resolved.identitiesOnly = parsed
		case "proxycommand":
			proxyCommand = value
		case "proxyjump":
			proxyJump = value
		case "hostkeyalias":
			hostKeyAlias = value
		default:
			optionName := strings.ToLower(key)
			if _, supported := pinnedOpenSSHConfigOptionNames[optionName]; supported {
				if resolved.openSSHOptions == nil {
					resolved.openSSHOptions = make(map[string]string)
				}
				resolved.openSSHOptions[optionName] = value
			}
		}
	}
	if proxyCommand != "" && !strings.EqualFold(proxyCommand, "none") || proxyJump != "" && !strings.EqualFold(proxyJump, "none") {
		return resolvedOpenSSHConfig{}, fmt.Errorf("ProxyCommand and ProxyJump are not supported for pinned targets; use a direct SSH alias or an explicit host profile")
	}
	if hostKeyAlias != "" {
		return resolvedOpenSSHConfig{}, fmt.Errorf("HostKeyAlias is not supported for pinned targets; remove it so host-key enrollment and strict verification use the resolved host")
	}
	if err := validatePinnedOpenSSHOptions(resolved.openSSHOptions); err != nil {
		return resolvedOpenSSHConfig{}, fmt.Errorf("effective SSH authentication or algorithm settings are invalid: %w", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return resolvedOpenSSHConfig{}, fmt.Errorf("effective SSH port is invalid")
	}
	config := VPSSSHConfig{Host: hostname, User: user, Port: port}
	if err := config.Validate(); err != nil {
		return resolvedOpenSSHConfig{}, fmt.Errorf("effective host, user, or port is invalid: %w", err)
	}
	for _, value := range append(slices.Clone(resolved.identityFiles), resolved.certificateFiles...) {
		if hasControlCharacters(value) {
			return resolvedOpenSSHConfig{}, fmt.Errorf("effective SSH identity path contains control characters")
		}
	}
	if hasControlCharacters(resolved.identityAgent) {
		return resolvedOpenSSHConfig{}, fmt.Errorf("effective SSH identity agent value contains control characters")
	}
	resolved.hostname, resolved.user, resolved.port = hostname, user, port
	return resolved, nil
}

func pinOpenSSHConfigAlias(config VPSSSHConfig, alias string, resolved resolvedOpenSSHConfig) VPSSSHConfig {
	config.HostAlias = alias
	config.Host = resolved.hostname
	config.User = resolved.user
	config.Port = resolved.port
	config.IdentityFile = ""
	config.IdentityFiles = slices.Clone(resolved.identityFiles)
	config.CertificateFiles = slices.Clone(resolved.certificateFiles)
	config.IdentityAgent = resolved.identityAgent
	config.IdentitiesOnly = resolved.identitiesOnly
	config.OpenSSHOptions = maps.Clone(resolved.openSSHOptions)
	config.ConfigSHA256 = resolved.fingerprint
	return config
}

func verifyOpenSSHConfigPin(ctx context.Context, config VPSSSHConfig, sshPath string) error {
	if config.HostAlias == "" {
		return nil
	}
	if err := config.Validate(); err != nil {
		return fmt.Errorf("saved SSH alias target is invalid: %w", err)
	}
	if config.ConfigSHA256 == "" {
		return fmt.Errorf("SSH config alias %q has no saved configuration pin; edit and save the private target profile", config.HostAlias)
	}
	resolved, err := resolveOpenSSHConfigAlias(ctx, config.HostAlias, sshPath)
	if err != nil {
		return err
	}
	if resolved.fingerprint != config.ConfigSHA256 || resolved.hostname != config.Host || resolved.user != config.User || resolved.port != config.Port || !slices.Equal(resolved.identityFiles, config.IdentityFiles) || !slices.Equal(resolved.certificateFiles, config.CertificateFiles) || resolved.identityAgent != config.IdentityAgent || resolved.identitiesOnly != config.IdentitiesOnly || !maps.Equal(resolved.openSSHOptions, config.OpenSSHOptions) {
		return fmt.Errorf("OpenSSH settings for alias %q changed since this target was saved; run nexssops target and save the profile again before using it", config.HostAlias)
	}
	return nil
}

func writePinnedOpenSSHConfig(config VPSSSHConfig) (string, error) {
	if err := config.Validate(); err != nil {
		return "", fmt.Errorf("invalid pinned SSH config: %w", err)
	}
	knownHostsPath, err := effectiveKnownHostsPath(config)
	if err != nil {
		return "", err
	}
	var contents strings.Builder
	fmt.Fprintf(&contents, "Host %s\n", config.HostAlias)
	options := []struct{ name, value string }{
		{name: "HostName", value: config.Host},
		{name: "User", value: config.User},
		{name: "UserKnownHostsFile", value: knownHostsPath},
	}
	for _, option := range options {
		quoted, err := openSSHConfigValue(option.value)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&contents, "  %s %s\n", option.name, quoted)
	}
	fmt.Fprintf(&contents, "  Port %d\n", config.Port)
	contents.WriteString("  IdentityFile none\n  CertificateFile none\n")
	for _, identityFile := range config.IdentityFiles {
		quoted, err := openSSHConfigValue(identityFile)
		if err != nil {
			return "", fmt.Errorf("invalid pinned SSH identity file value")
		}
		fmt.Fprintf(&contents, "  IdentityFile %s\n", quoted)
	}
	for _, certificateFile := range config.CertificateFiles {
		quoted, err := openSSHConfigValue(certificateFile)
		if err != nil {
			return "", fmt.Errorf("invalid pinned SSH certificate file value")
		}
		fmt.Fprintf(&contents, "  CertificateFile %s\n", quoted)
	}
	if config.IdentityAgent != "" {
		quoted, err := openSSHConfigValue(config.IdentityAgent)
		if err != nil {
			return "", fmt.Errorf("invalid pinned SSH identity agent value")
		}
		fmt.Fprintf(&contents, "  IdentityAgent %s\n", quoted)
	}
	if config.IdentitiesOnly {
		contents.WriteString("  IdentitiesOnly yes\n")
	} else {
		contents.WriteString("  IdentitiesOnly no\n")
	}
	optionNames := make([]string, 0, len(config.OpenSSHOptions))
	for name := range config.OpenSSHOptions {
		optionNames = append(optionNames, name)
	}
	sort.Strings(optionNames)
	for _, name := range optionNames {
		value := config.OpenSSHOptions[name]
		if _, isBoolean := pinnedOpenSSHBooleanOptions[name]; isBoolean {
			parsed, err := parseOpenSSHBoolean(value)
			if err != nil {
				return "", fmt.Errorf("invalid pinned OpenSSH boolean option")
			}
			if parsed {
				value = "yes"
			} else {
				value = "no"
			}
		}
		if name == "requiredrsasize" {
			size, err := strconv.Atoi(value)
			if err != nil || size < 1 {
				return "", fmt.Errorf("invalid pinned RequiredRSASize")
			}
			value = strconv.Itoa(size)
		}
		quoted, err := openSSHConfigValue(value)
		if err != nil {
			return "", fmt.Errorf("invalid pinned OpenSSH option value")
		}
		fmt.Fprintf(&contents, "  %s %s\n", pinnedOpenSSHConfigOptionNames[name], quoted)
	}
	contents.WriteString("  ProxyCommand none\n  ProxyJump none\n")
	contents.WriteString("  CanonicalizeHostname no\n  ClearAllForwardings yes\n  ForwardAgent no\n  ForwardX11 no\n  PermitLocalCommand no\n")

	file, err := os.CreateTemp("", ".nexss-ops-ssh-*.conf")
	if err != nil {
		return "", fmt.Errorf("create temporary pinned OpenSSH config")
	}
	path := file.Name()
	removeOnError := true
	defer func() {
		if removeOnError {
			_ = os.Remove(path)
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return "", fmt.Errorf("secure temporary pinned OpenSSH config")
	}
	if _, err := io.WriteString(file, contents.String()); err != nil {
		_ = file.Close()
		return "", fmt.Errorf("write temporary pinned OpenSSH config")
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("close temporary pinned OpenSSH config")
	}
	removeOnError = false
	return path, nil
}
