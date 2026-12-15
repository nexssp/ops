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

var (
	concreteSSHHostAliasPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	sendEnvPattern              = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_*?-]*$`)
)

type resolvedOpenSSHConfig struct {
	hostname         string
	user             string
	port             int
	identityFiles    []string
	certificateFiles []string
	identityAgent    string
	identitiesOnly   bool
	openSSHOptions   map[string]string
	allOptions       map[string][]string
	fingerprint      string
}

// pinnedOpenSSHConfigOptionNames carries user options that are preserved in the
// isolated profile; OPS writes transport and host-key safety options itself.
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
	"sendenv":                      "SendEnv",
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

// forcedOpenSSHConfigOptionValues is enforced in every isolated execution
// config and on the command line. A conflicting source value is rejected.
var forcedOpenSSHConfigOptionValues = map[string]string{
	"batchmode":                        "yes",
	"canonicalizehostname":             "no",
	"checkhostip":                      "no",
	"clearallforwardings":              "yes",
	"compression":                      "no",
	"connectionattempts":               "1",
	"connecttimeout":                   "15",
	"controlmaster":                    "no",
	"controlpath":                      "none",
	"controlpersist":                   "no",
	"escapechar":                       "none",
	"forwardagent":                     "no",
	"forwardx11":                       "no",
	"forwardx11trusted":                "no",
	"globalknownhostsfile":             "none",
	"hashknownhosts":                   "yes",
	"nohostauthenticationforlocalhost": "no",
	"permitlocalcommand":               "no",
	"proxycommand":                     "none",
	"proxyjump":                        "none",
	"proxyusefdpass":                   "no",
	"requesttty":                       "no",
	"serveralivecountmax":              "2",
	"serveraliveinterval":              "15",
	"sessiontype":                      "default",
	"stdinnull":                        "no",
	"stricthostkeychecking":            "yes",
	"syslogfacility":                   "user",
	"tcpkeepalive":                     "yes",
	"tunnel":                           "no",
	"updatehostkeys":                   "no",
	"verifyhostkeydns":                 "no",
	"visualhostkey":                    "no",
}

var openSSHConfigOptionDisplayNames = map[string]string{
	"addressfamily": "AddressFamily", "addkeystoagent": "AddKeysToAgent", "bindaddress": "BindAddress",
	"bindinterface": "BindInterface", "canonicaldomains": "CanonicalDomains", "canonicalizefallbacklocal": "CanonicalizeFallbackLocal",
	"canonicalizemaxdots": "CanonicalizeMaxDots", "canonicalizepermittedcnames": "CanonicalizePermittedCNAMEs",
	"knownhostscommand": "KnownHostsCommand", "numberofpasswordprompts": "NumberOfPasswordPrompts",
	"revokedhostkeys": "RevokedHostKeys", "authenticationmethods": "AuthenticationMethods",
	"localcommand": "LocalCommand", "remoteforward": "RemoteForward", "localforward": "LocalForward",
	"dynamicforward": "DynamicForward", "remotecmd": "RemoteCommand", "setenv": "SetEnv", "ipqos": "IPQoS",
	"rekeylimit": "RekeyLimit", "stdinnull": "StdinNull", "userknownhostsfile": "UserKnownHostsFile",
}

var pinnedOpenSSHPolicyOptions = []struct{ name, value string }{
	{name: "BatchMode", value: "yes"},
	{name: "CanonicalizeHostname", value: "no"},
	{name: "CheckHostIP", value: "no"},
	{name: "ClearAllForwardings", value: "yes"},
	{name: "Compression", value: "no"},
	{name: "ConnectionAttempts", value: "1"},
	{name: "ConnectTimeout", value: "15"},
	{name: "ControlMaster", value: "no"},
	{name: "ControlPath", value: "none"},
	{name: "ControlPersist", value: "no"},
	{name: "EscapeChar", value: "none"},
	{name: "ForwardAgent", value: "no"},
	{name: "ForwardX11", value: "no"},
	{name: "ForwardX11Trusted", value: "no"},
	{name: "GlobalKnownHostsFile", value: "none"},
	{name: "HashKnownHosts", value: "yes"},
	{name: "NoHostAuthenticationForLocalhost", value: "no"},
	{name: "PermitLocalCommand", value: "no"},
	{name: "ProxyCommand", value: "none"},
	{name: "ProxyJump", value: "none"},
	{name: "ProxyUseFdpass", value: "no"},
	{name: "RequestTTY", value: "no"},
	{name: "ServerAliveCountMax", value: "2"},
	{name: "ServerAliveInterval", value: "15"},
	{name: "SessionType", value: "default"},
	{name: "StdinNull", value: "no"},
	{name: "StrictHostKeyChecking", value: "yes"},
	{name: "SyslogFacility", value: "USER"},
	{name: "TCPKeepAlive", value: "yes"},
	{name: "Tunnel", value: "no"},
	{name: "UpdateHostKeys", value: "no"},
	{name: "VerifyHostKeyDNS", value: "no"},
	{name: "VisualHostKey", value: "no"},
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
		if name == "sendenv" {
			patterns, err := splitOpenSSHConfigWords(value)
			if err != nil || len(patterns) == 0 {
				return fmt.Errorf("pinned SendEnv must contain at least one safe variable pattern")
			}
			for _, pattern := range patterns {
				if !sendEnvPattern.MatchString(pattern) {
					return fmt.Errorf("pinned SendEnv contains an unsupported variable pattern")
				}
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

type openSSHConfigAliasChoice struct {
	alias string
	openSSHConfigAliasSettings
	selectorSHA256 string
	label          string
}

type openSSHConfigAliasBlock struct {
	patterns []string
	global   bool
	aliases  []string
	openSSHConfigAliasSettings
}

type openSSHConfigAliasSettings struct {
	hostname              string
	hostnameSet           bool
	user                  string
	userSet               bool
	port                  int
	portSet               bool
	identityFiles         []string
	identityFilesSet      bool
	identityFilesReset    bool
	certificateFiles      []string
	certificateFilesSet   bool
	certificateFilesReset bool
	identityAgent         string
	identityAgentSet      bool
	identitiesOnly        bool
	identitiesOnlySet     bool
	openSSHOptions        map[string]string
	unsupportedDirectives []string
	proxyCommand          string
	proxyCommandSet       bool
	proxyJump             string
	proxyJumpSet          bool
	hostKeyAlias          string
	hostKeyAliasSet       bool
}

func listOpenSSHConfigAliasChoices() ([]openSSHConfigAliasChoice, error) {
	paths, err := defaultOpenSSHConfigPaths()
	if err != nil {
		return nil, err
	}
	return listOpenSSHConfigAliasChoicesAt(paths)
}

func listOpenSSHConfigAliasChoicesAt(paths []string) ([]openSSHConfigAliasChoice, error) {
	blocks, err := readOpenSSHConfigAliasBlocksAt(paths)
	if err != nil {
		return nil, err
	}

	allAliases := make(map[string]struct{})
	byAlias := make(map[string]map[string]openSSHConfigAliasChoice)
	for _, block := range blocks {
		for _, alias := range block.aliases {
			allAliases[alias] = struct{}{}
		}
		if !block.hasProfileSettings() {
			continue
		}
		for _, alias := range block.aliases {
			if !sshHostPatternsMatchAlias(block.patterns, alias) {
				continue
			}
			settings := composeOpenSSHConfigAliasSettings(blocks, alias, block)
			selector := sshConfigAliasSelectorSHA256(alias, settings)
			if byAlias[alias] == nil {
				byAlias[alias] = make(map[string]openSSHConfigAliasChoice)
			}
			byAlias[alias][selector] = openSSHConfigAliasChoice{
				alias:                      alias,
				openSSHConfigAliasSettings: settings,
				selectorSHA256:             selector,
			}
		}
	}

	aliases := make([]string, 0, len(allAliases))
	for alias := range allAliases {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	choices := make([]openSSHConfigAliasChoice, 0, len(aliases))
	for _, alias := range aliases {
		variants := byAlias[alias]
		if len(variants) == 0 {
			choices = append(choices, openSSHConfigAliasChoice{alias: alias, label: alias})
			continue
		}
		if len(variants) == 1 {
			for _, choice := range variants {
				choices = append(choices, choice)
			}
			continue
		}
		variantChoices := make([]openSSHConfigAliasChoice, 0, len(variants))
		for _, choice := range variants {
			variantChoices = append(variantChoices, choice)
		}
		sort.Slice(variantChoices, func(i, j int) bool {
			return openSSHConfigAliasChoiceSortKey(variantChoices[i]) < openSSHConfigAliasChoiceSortKey(variantChoices[j])
		})
		choices = append(choices, variantChoices...)
	}
	return choices, nil
}

func (settings openSSHConfigAliasSettings) hasProfileSettings() bool {
	return settings.hostnameSet || settings.userSet || settings.portSet || settings.identityFilesSet || settings.certificateFilesSet || settings.identityAgentSet || settings.identitiesOnlySet || len(settings.openSSHOptions) > 0 || len(settings.unsupportedDirectives) > 0 || settings.proxyCommandSet || settings.proxyJumpSet || settings.hostKeyAliasSet
}

func composeOpenSSHConfigAliasSettings(blocks []*openSSHConfigAliasBlock, alias string, selected *openSSHConfigAliasBlock) openSSHConfigAliasSettings {
	var composed openSSHConfigAliasSettings
	for _, block := range blocks {
		if !block.global && !sshHostPatternsMatchAlias(block.patterns, alias) {
			continue
		}
		if selected != nil && block != selected && openSSHConfigBlockHasLiteralAlias(block, alias) {
			continue
		}
		settings := block.openSSHConfigAliasSettings
		if settings.hostnameSet && !composed.hostnameSet {
			composed.hostname, composed.hostnameSet = settings.hostname, true
		}
		if settings.userSet && !composed.userSet {
			composed.user, composed.userSet = settings.user, true
		}
		if settings.portSet && !composed.portSet {
			composed.port, composed.portSet = settings.port, true
		}
		if settings.identityFilesSet {
			if settings.identityFilesReset {
				composed.identityFiles = nil
				composed.identityFilesReset = true
			}
			composed.identityFiles = append(composed.identityFiles, settings.identityFiles...)
			composed.identityFilesSet = true
		}
		if settings.certificateFilesSet {
			if settings.certificateFilesReset {
				composed.certificateFiles = nil
				composed.certificateFilesReset = true
			}
			composed.certificateFiles = append(composed.certificateFiles, settings.certificateFiles...)
			composed.certificateFilesSet = true
		}
		if settings.identityAgentSet && !composed.identityAgentSet {
			composed.identityAgent, composed.identityAgentSet = settings.identityAgent, true
		}
		if settings.identitiesOnlySet && !composed.identitiesOnlySet {
			composed.identitiesOnly, composed.identitiesOnlySet = settings.identitiesOnly, true
		}
		if settings.proxyCommandSet && !composed.proxyCommandSet {
			composed.proxyCommand, composed.proxyCommandSet = settings.proxyCommand, true
		}
		if settings.proxyJumpSet && !composed.proxyJumpSet {
			composed.proxyJump, composed.proxyJumpSet = settings.proxyJump, true
		}
		if settings.hostKeyAliasSet && !composed.hostKeyAliasSet {
			composed.hostKeyAlias, composed.hostKeyAliasSet = settings.hostKeyAlias, true
		}
		if len(settings.openSSHOptions) > 0 && composed.openSSHOptions == nil {
			composed.openSSHOptions = make(map[string]string)
		}
		for name, value := range settings.openSSHOptions {
			if name == "sendenv" {
				if composed.openSSHOptions[name] == "" {
					composed.openSSHOptions[name] = value
				} else {
					composed.openSSHOptions[name] += " " + value
				}
			} else if _, exists := composed.openSSHOptions[name]; !exists {
				composed.openSSHOptions[name] = value
			}
		}
		for _, name := range settings.unsupportedDirectives {
			appendUnsupportedSSHConfigDirective(&composed, name)
		}
	}
	return composed
}

func openSSHConfigBlockHasLiteralAlias(block *openSSHConfigAliasBlock, alias string) bool {
	for _, pattern := range block.patterns {
		if !strings.HasPrefix(pattern, "!") && strings.EqualFold(pattern, alias) {
			return true
		}
	}
	return false
}

func cloneOpenSSHConfigAliasSettings(settings openSSHConfigAliasSettings) openSSHConfigAliasSettings {
	settings.identityFiles = slices.Clone(settings.identityFiles)
	settings.certificateFiles = slices.Clone(settings.certificateFiles)
	settings.openSSHOptions = maps.Clone(settings.openSSHOptions)
	settings.unsupportedDirectives = slices.Clone(settings.unsupportedDirectives)
	return settings
}

func openSSHConfigAliasChoiceSortKey(choice openSSHConfigAliasChoice) string {
	return strings.Join([]string{choice.hostname, choice.user, strconv.Itoa(choice.port), strings.Join(choice.identityFiles, ","), strings.Join(choice.certificateFiles, ","), choice.identityAgent, choice.selectorSHA256}, "\x00")
}

func formatOpenSSHConfigAliasChoice(choice openSSHConfigAliasChoice, resolved resolvedOpenSSHConfig) string {
	hostname := resolved.hostname
	if strings.Contains(hostname, ":") && !strings.HasPrefix(hostname, "[") {
		hostname = "[" + hostname + "]"
	}
	details := []string{"destination=" + resolved.user + "@" + hostname + ":" + strconv.Itoa(resolved.port), "user=" + resolved.user}
	if len(resolved.identityFiles) == 0 {
		identityFilesDisabled := slices.ContainsFunc(resolved.allOptions["identityfile"], func(value string) bool {
			return strings.EqualFold(value, "none")
		})
		if identityFilesDisabled {
			details = append(details, "keys=none (IdentityFile none)")
		} else {
			details = append(details, "keys=SSH defaults")
		}
	} else {
		details = append(details, "keys="+strings.Join(resolved.identityFiles, ","))
	}
	if len(resolved.certificateFiles) > 0 {
		details = append(details, "certs="+strings.Join(resolved.certificateFiles, ","))
	} else if choice.certificateFilesSet && choice.certificateFilesReset {
		details = append(details, "certs=none (CertificateFile none)")
	}
	if resolved.identityAgent != "" {
		details = append(details, "agent="+resolved.identityAgent)
	}
	if resolved.identitiesOnly {
		details = append(details, "identities-only=yes")
	} else {
		details = append(details, "identities-only=no")
	}
	optionNames := make([]string, 0, len(choice.openSSHOptions))
	for name := range choice.openSSHOptions {
		optionNames = append(optionNames, name)
	}
	sort.Strings(optionNames)
	for _, name := range optionNames {
		details = append(details, name+"="+choice.openSSHOptions[name])
	}
	return choice.alias + " | " + strings.Join(details, " | ")
}

func sshConfigAliasSelectorSHA256(alias string, settings openSSHConfigAliasSettings) string {
	var selector strings.Builder
	values := []string{
		alias, settings.hostname, strconv.FormatBool(settings.hostnameSet), settings.user, strconv.FormatBool(settings.userSet),
		strconv.Itoa(settings.port), strconv.FormatBool(settings.portSet), strconv.FormatBool(settings.identityFilesSet), strconv.FormatBool(settings.identityFilesReset),
		strconv.FormatBool(settings.certificateFilesSet), strconv.FormatBool(settings.certificateFilesReset), settings.identityAgent, strconv.FormatBool(settings.identityAgentSet),
		strconv.FormatBool(settings.identitiesOnly), strconv.FormatBool(settings.identitiesOnlySet), settings.proxyCommand,
		strconv.FormatBool(settings.proxyCommandSet), settings.proxyJump, strconv.FormatBool(settings.proxyJumpSet), settings.hostKeyAlias,
		strconv.FormatBool(settings.hostKeyAliasSet),
	}
	values = append(values, settings.identityFiles...)
	values = append(values, settings.certificateFiles...)
	values = append(values, settings.unsupportedDirectives...)
	optionNames := make([]string, 0, len(settings.openSSHOptions))
	for name := range settings.openSSHOptions {
		optionNames = append(optionNames, name)
	}
	sort.Strings(optionNames)
	for _, name := range optionNames {
		values = append(values, name, settings.openSSHOptions[name])
	}
	for _, value := range values {
		fmt.Fprintf(&selector, "%d:", len(value))
		selector.WriteString(value)
	}
	digest := sha256.Sum256([]byte(selector.String()))
	return hex.EncodeToString(digest[:])
}

func readOpenSSHConfigAliasBlocksAt(paths []string) ([]*openSSHConfigAliasBlock, error) {
	var blocks []*openSSHConfigAliasBlock
	visited := make(map[string]struct{})
	filesRead := 0
	for _, path := range paths {
		globalBlock := &openSSHConfigAliasBlock{global: true}
		blocks = append(blocks, globalBlock)
		currentBlock := globalBlock
		if err := readOpenSSHConfigAliasBlocks(path, 0, visited, &filesRead, &blocks, &currentBlock); err != nil {
			return nil, err
		}
	}
	return blocks, nil
}

func unsupportedSSHConfigDirectivesForAlias(paths []string, alias string) ([]string, error) {
	blocks, err := readOpenSSHConfigAliasBlocksAt(paths)
	if err != nil {
		return nil, err
	}
	return unsupportedSSHConfigDirectivesFromBlocks(blocks, alias), nil
}

func unsupportedSSHConfigDirectivesFromBlocks(blocks []*openSSHConfigAliasBlock, alias string) []string {
	unsupported := make(map[string]struct{})
	for _, block := range blocks {
		if !block.global && !sshHostPatternsMatchAlias(block.patterns, alias) {
			continue
		}
		for _, name := range block.unsupportedDirectives {
			unsupported[name] = struct{}{}
		}
		if block.proxyCommandSet && block.proxyCommand != "" && !strings.EqualFold(block.proxyCommand, "none") {
			unsupported["proxycommand"] = struct{}{}
		}
		if block.proxyJumpSet && block.proxyJump != "" && !strings.EqualFold(block.proxyJump, "none") {
			unsupported["proxyjump"] = struct{}{}
		}
		if block.hostKeyAliasSet {
			unsupported["hostkeyalias"] = struct{}{}
		}
	}
	result := make([]string, 0, len(unsupported))
	for name := range unsupported {
		result = append(result, name)
	}
	sort.Strings(result)
	return result
}

func sshHostPatternsMatchAlias(patterns []string, alias string) bool {
	hasPositive, positiveMatch := false, false
	for _, pattern := range patterns {
		negated := strings.HasPrefix(pattern, "!")
		pattern = strings.TrimPrefix(pattern, "!")
		if pattern == "" {
			continue
		}
		matched := sshHostPatternMatches(pattern, alias)
		if negated && matched {
			return false
		}
		if !negated {
			hasPositive = true
			positiveMatch = positiveMatch || matched
		}
	}
	return hasPositive && positiveMatch
}

func sshHostPatternMatches(pattern, alias string) bool {
	pattern, alias = strings.ToLower(pattern), strings.ToLower(alias)
	previous := make([]bool, len(alias)+1)
	previous[0] = true
	for _, token := range pattern {
		current := make([]bool, len(alias)+1)
		if token == '*' {
			current[0] = previous[0]
			for index := 1; index <= len(alias); index++ {
				current[index] = previous[index] || current[index-1]
			}
		} else {
			for index := 1; index <= len(alias); index++ {
				current[index] = previous[index-1] && (token == '?' || byte(token) == alias[index-1])
			}
		}
		previous = current
	}
	return previous[len(alias)]
}

func openSSHOptionValuesEqual(actual, expected string) bool {
	actualBoolean, actualErr := parseOpenSSHBoolean(actual)
	expectedBoolean, expectedErr := parseOpenSSHBoolean(expected)
	if actualErr == nil && expectedErr == nil {
		return actualBoolean == expectedBoolean
	}
	return strings.EqualFold(strings.Join(strings.Fields(actual), " "), strings.Join(strings.Fields(expected), " "))
}

func unsupportedOpenSSHEffectiveOptions(resolved, baseline resolvedOpenSSHConfig) []string {
	names := make(map[string]struct{}, len(resolved.allOptions)+len(baseline.allOptions))
	for name := range resolved.allOptions {
		names[name] = struct{}{}
	}
	for name := range baseline.allOptions {
		names[name] = struct{}{}
	}
	unsupported := make([]string, 0)
	for name := range names {
		if slices.Equal(resolved.allOptions[name], baseline.allOptions[name]) {
			continue
		}
		if _, profileField := map[string]struct{}{
			"hostname": {}, "user": {}, "port": {}, "identityfile": {}, "certificatefile": {}, "identityagent": {}, "identitiesonly": {},
		}[name]; profileField {
			continue
		}
		if _, pinned := pinnedOpenSSHConfigOptionNames[name]; pinned {
			continue
		}
		if _, forced := forcedOpenSSHConfigOptionValues[name]; forced {
			continue
		}
		unsupported = append(unsupported, name)
	}
	sort.Strings(unsupported)
	return unsupported
}

func unsupportedOpenSSHSettingsError(names []string) error {
	if len(names) == 0 {
		return nil
	}
	unsupported := make([]string, 0, len(names))
	conflicts := make([]string, 0, len(names))
	for _, name := range names {
		display := openSSHOptionDisplayName(name)
		if expected, forced := forcedOpenSSHConfigOptionValues[name]; forced {
			conflicts = append(conflicts, display+" (OPS requires "+expected+")")
		} else {
			unsupported = append(unsupported, display)
		}
	}
	parts := make([]string, 0, 2)
	if len(unsupported) > 0 {
		parts = append(parts, "cannot be preserved: "+strings.Join(unsupported, ", "))
	}
	if len(conflicts) > 0 {
		parts = append(parts, "conflict with the pinned OPS policy: "+strings.Join(conflicts, ", "))
	}
	return fmt.Errorf("SSH profile settings %s; remove or change those directives, or choose the explicit host, user, and port option", strings.Join(parts, "; "))
}

func openSSHOptionDisplayName(name string) string {
	if display, exists := openSSHConfigOptionDisplayNames[name]; exists {
		return display
	}
	if display, exists := pinnedOpenSSHConfigOptionNames[name]; exists {
		return display
	}
	for _, option := range pinnedOpenSSHPolicyOptions {
		if strings.EqualFold(option.name, name) {
			return option.name
		}
	}
	if name == "" {
		return "(unknown option)"
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

func appendUnsupportedSSHConfigDirective(settings *openSSHConfigAliasSettings, name string) {
	if !slices.Contains(settings.unsupportedDirectives, name) {
		settings.unsupportedDirectives = append(settings.unsupportedDirectives, name)
	}
}

func readOpenSSHConfigAliasBlocks(configPath string, depth int, visited map[string]struct{}, filesRead *int, blocks *[]*openSSHConfigAliasBlock, currentBlock **openSSHConfigAliasBlock) error {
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
	defer delete(visited, resolvedPath)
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
			block := &openSSHConfigAliasBlock{patterns: slices.Clone(words[1:])}
			for _, pattern := range words[1:] {
				if !strings.HasPrefix(pattern, "!") && concreteSSHHostAliasPattern.MatchString(pattern) {
					block.aliases = append(block.aliases, pattern)
				}
			}
			*currentBlock = block
			*blocks = append(*blocks, block)
		case "match":
			containsExec, err := openSSHMatchContainsExec(words[1:])
			if err != nil {
				return fmt.Errorf("SSH config %q has an unsupported Match criterion; refusing to invoke ssh -G: %w", resolvedPath, err)
			}
			if containsExec {
				return fmt.Errorf("SSH config %q contains a Match exec criterion; refusing to invoke ssh -G because it can execute configured commands", resolvedPath)
			}
			return fmt.Errorf("SSH config %q contains a conditional Match block; move the settings into a Host block or use an explicit host profile", resolvedPath)
		case "include":
			for _, includePattern := range words[1:] {
				matches, err := expandSSHIncludePattern(includePattern, filepath.Dir(resolvedPath))
				if err != nil {
					return err
				}
				for _, match := range matches {
					if err := readOpenSSHConfigAliasBlocks(match, depth+1, visited, filesRead, blocks, currentBlock); err != nil {
						return err
					}
				}
			}
		case "hostname":
			if *currentBlock != nil && len(words) > 1 && !(*currentBlock).hostnameSet {
				(*currentBlock).hostname, (*currentBlock).hostnameSet = words[1], true
			}
		case "user":
			if *currentBlock != nil && len(words) > 1 && !(*currentBlock).userSet {
				(*currentBlock).user, (*currentBlock).userSet = words[1], true
			}
		case "port":
			if *currentBlock != nil && len(words) > 1 && !(*currentBlock).portSet {
				port, err := strconv.Atoi(words[1])
				if err != nil {
					return fmt.Errorf("SSH config %q has an invalid port in a Host block", resolvedPath)
				}
				(*currentBlock).port, (*currentBlock).portSet = port, true
			}
		case "identityfile":
			if *currentBlock != nil && len(words) > 1 {
				(*currentBlock).identityFilesSet = true
				if strings.EqualFold(words[1], "none") {
					(*currentBlock).identityFiles = nil
					(*currentBlock).identityFilesReset = true
				} else {
					(*currentBlock).identityFiles = append((*currentBlock).identityFiles, words[1])
				}
			}
		case "certificatefile":
			if *currentBlock != nil && len(words) > 1 {
				(*currentBlock).certificateFilesSet = true
				if strings.EqualFold(words[1], "none") {
					(*currentBlock).certificateFiles = nil
					(*currentBlock).certificateFilesReset = true
				} else {
					(*currentBlock).certificateFiles = append((*currentBlock).certificateFiles, words[1])
				}
			}
		case "identityagent":
			if *currentBlock != nil && len(words) > 1 && !(*currentBlock).identityAgentSet {
				(*currentBlock).identityAgent, (*currentBlock).identityAgentSet = words[1], true
			}
		case "identitiesonly":
			if *currentBlock != nil && len(words) > 1 && !(*currentBlock).identitiesOnlySet {
				value, err := parseOpenSSHBoolean(words[1])
				if err != nil {
					return fmt.Errorf("SSH config %q has an invalid IdentitiesOnly value in a Host block", resolvedPath)
				}
				(*currentBlock).identitiesOnly, (*currentBlock).identitiesOnlySet = value, true
			}
		case "proxycommand":
			if *currentBlock != nil && len(words) > 1 && !(*currentBlock).proxyCommandSet {
				(*currentBlock).proxyCommand, (*currentBlock).proxyCommandSet = strings.Join(words[1:], " "), true
			}
		case "proxyjump":
			if *currentBlock != nil && len(words) > 1 && !(*currentBlock).proxyJumpSet {
				(*currentBlock).proxyJump, (*currentBlock).proxyJumpSet = words[1], true
			}
		case "hostkeyalias":
			if *currentBlock != nil && len(words) > 1 && !(*currentBlock).hostKeyAliasSet {
				(*currentBlock).hostKeyAlias, (*currentBlock).hostKeyAliasSet = words[1], true
			}
		default:
			if *currentBlock == nil {
				break
			}
			name := strings.ToLower(words[0])
			if len(words) < 2 {
				appendUnsupportedSSHConfigDirective(&(*currentBlock).openSSHConfigAliasSettings, name)
				break
			}
			if expected, forced := forcedOpenSSHConfigOptionValues[name]; forced {
				if !openSSHOptionValuesEqual(strings.Join(words[1:], " "), expected) {
					appendUnsupportedSSHConfigDirective(&(*currentBlock).openSSHConfigAliasSettings, name)
				}
				break
			}
			if _, supported := pinnedOpenSSHConfigOptionNames[name]; supported {
				if (*currentBlock).openSSHOptions == nil {
					(*currentBlock).openSSHOptions = make(map[string]string)
				}
				value := strings.Join(words[1:], " ")
				if name == "sendenv" && (*currentBlock).openSSHOptions[name] != "" {
					(*currentBlock).openSSHOptions[name] += " " + value
				} else if (*currentBlock).openSSHOptions[name] == "" {
					(*currentBlock).openSSHOptions[name] = value
				}
				break
			}
			appendUnsupportedSSHConfigDirective(&(*currentBlock).openSSHConfigAliasSettings, name)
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
	defer delete(visited, resolvedPath)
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
			return fmt.Errorf("SSH config %q contains a conditional Match block; move the settings into a Host block or use an explicit host profile", resolvedPath)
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
	runes := []rune(line)
	for index, char := range runes {
		if escaped {
			word.WriteRune(char)
			escaped, started = false, true
			continue
		}
		if char == '\\' && quote != '\'' {
			if index+1 < len(runes) {
				next := runes[index+1]
				if next == ' ' || next == '\t' || next == '\r' || next == '#' || next == '\'' || next == '"' || next == '\\' {
					escaped, started = true, true
					continue
				}
			}
			word.WriteRune(char)
			started = true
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
	paths, err := defaultOpenSSHConfigPaths()
	if err != nil {
		return resolvedOpenSSHConfig{}, err
	}
	unsupported, err := unsupportedSSHConfigDirectivesForAlias(paths, alias)
	if err != nil {
		return resolvedOpenSSHConfig{}, err
	}
	if err := unsupportedOpenSSHSettingsError(unsupported); err != nil {
		return resolvedOpenSSHConfig{}, err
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
	baselineOutput := boundedSSHConfigOutput{}
	baselineCommand := exec.CommandContext(resolveContext, sshPath, "-G", "-F", os.DevNull, alias)
	baselineCommand.Stdout = &baselineOutput
	baselineCommand.Stderr = io.Discard
	if err := baselineCommand.Run(); err != nil {
		clear(output.data)
		clear(baselineOutput.data)
		if resolveContext.Err() != nil {
			return resolvedOpenSSHConfig{}, fmt.Errorf("resolving clean SSH config baseline for alias %q timed out or was canceled", alias)
		}
		return resolvedOpenSSHConfig{}, fmt.Errorf("OpenSSH could not resolve a clean config baseline for alias %q", alias)
	}
	if baselineOutput.exceeded {
		clear(output.data)
		clear(baselineOutput.data)
		return resolvedOpenSSHConfig{}, fmt.Errorf("OpenSSH clean config output for alias %q exceeds the safety limit", alias)
	}
	baseline, err := parseResolvedOpenSSHConfig(baselineOutput.data)
	clear(baselineOutput.data)
	if err != nil {
		clear(output.data)
		return resolvedOpenSSHConfig{}, fmt.Errorf("OpenSSH clean config baseline for alias %q is invalid: %w", alias, err)
	}
	if unsupported := unsupportedOpenSSHEffectiveOptions(resolved, baseline); len(unsupported) > 0 {
		clear(output.data)
		return resolvedOpenSSHConfig{}, unsupportedOpenSSHSettingsError(unsupported)
	}
	digest := sha256.Sum256(output.data)
	resolved.fingerprint = hex.EncodeToString(digest[:])
	clear(output.data)
	return resolved, nil
}

func resolveOpenSSHConfigAliasChoice(ctx context.Context, choice openSSHConfigAliasChoice, sshPath string) (resolvedOpenSSHConfig, error) {
	if choice.selectorSHA256 != "" {
		return resolveComposedOpenSSHConfigAliasChoice(ctx, choice, sshPath)
	}
	return resolveOpenSSHConfigAlias(ctx, choice.alias, sshPath)
}

func resolveComposedOpenSSHConfigAliasChoice(ctx context.Context, choice openSSHConfigAliasChoice, sshPath string) (resolvedOpenSSHConfig, error) {
	if err := unsupportedOpenSSHSettingsError(choice.unsupportedDirectives); err != nil {
		return resolvedOpenSSHConfig{}, err
	}
	if choice.proxyCommandSet && choice.proxyCommand != "" && !strings.EqualFold(choice.proxyCommand, "none") || choice.proxyJumpSet && choice.proxyJump != "" && !strings.EqualFold(choice.proxyJump, "none") {
		return resolvedOpenSSHConfig{}, fmt.Errorf("ProxyCommand and ProxyJump are not supported for pinned targets; use a direct SSH alias or an explicit host profile")
	}
	if choice.hostKeyAliasSet && choice.hostKeyAlias != "" {
		return resolvedOpenSSHConfig{}, fmt.Errorf("HostKeyAlias is not supported for pinned targets; remove it so host-key enrollment and strict verification use the resolved host")
	}
	if err := validatePinnedOpenSSHOptions(choice.openSSHOptions); err != nil {
		return resolvedOpenSSHConfig{}, fmt.Errorf("selected SSH profile has invalid authentication or algorithm settings: %w", err)
	}
	configPath, err := writeOpenSSHResolutionConfig(choice.alias, choice.openSSHConfigAliasSettings)
	if err != nil {
		return resolvedOpenSSHConfig{}, err
	}
	defer os.Remove(configPath)
	if sshPath == "" {
		sshPath = "ssh"
	}
	resolveContext, cancel := context.WithTimeout(ctx, sshConfigResolveTimeout)
	defer cancel()
	command := exec.CommandContext(resolveContext, sshPath, "-G", "-F", configPath, choice.alias)
	var output boundedSSHConfigOutput
	command.Stdout = &output
	command.Stderr = io.Discard
	if err := command.Run(); err != nil {
		clear(output.data)
		if resolveContext.Err() != nil {
			return resolvedOpenSSHConfig{}, fmt.Errorf("resolving selected SSH profile %q with ssh -G timed out or was canceled", choice.alias)
		}
		return resolvedOpenSSHConfig{}, fmt.Errorf("OpenSSH could not resolve selected profile %q", choice.alias)
	}
	if output.exceeded {
		clear(output.data)
		return resolvedOpenSSHConfig{}, fmt.Errorf("OpenSSH output for selected profile %q exceeds the safety limit", choice.alias)
	}
	resolved, err := parseResolvedOpenSSHConfig(output.data)
	if err != nil {
		clear(output.data)
		return resolvedOpenSSHConfig{}, fmt.Errorf("selected OpenSSH profile %q is invalid: %w", choice.alias, err)
	}
	digestInput := make([]byte, 0, len(output.data)+len(choice.selectorSHA256)+1)
	digestInput = append(digestInput, output.data...)
	digestInput = append(digestInput, 0)
	digestInput = append(digestInput, choice.selectorSHA256...)
	digest := sha256.Sum256(digestInput)
	clear(digestInput)
	clear(output.data)
	resolved.fingerprint = hex.EncodeToString(digest[:])
	return resolved, nil
}

func writeOpenSSHResolutionConfig(alias string, settings openSSHConfigAliasSettings) (string, error) {
	if !concreteSSHHostAliasPattern.MatchString(alias) {
		return "", fmt.Errorf("SSH config alias must be a concrete host name")
	}
	var contents strings.Builder
	fmt.Fprintf(&contents, "Host %s\n", alias)
	writeValue := func(name, value string) error {
		quoted, err := openSSHConfigValue(value)
		if err != nil {
			return err
		}
		fmt.Fprintf(&contents, "  %s %s\n", name, quoted)
		return nil
	}
	if settings.hostnameSet {
		if err := writeValue("HostName", settings.hostname); err != nil {
			return "", fmt.Errorf("invalid selected SSH host name")
		}
	}
	if settings.userSet {
		if err := writeValue("User", settings.user); err != nil {
			return "", fmt.Errorf("invalid selected SSH user")
		}
	}
	if settings.portSet {
		fmt.Fprintf(&contents, "  Port %d\n", settings.port)
	}
	if settings.identityFilesReset {
		contents.WriteString("  IdentityFile none\n")
	}
	if settings.identityFilesSet {
		for _, identityFile := range settings.identityFiles {
			if err := writeValue("IdentityFile", identityFile); err != nil {
				return "", fmt.Errorf("invalid selected SSH identity file")
			}
		}
	}
	if settings.certificateFilesReset {
		contents.WriteString("  CertificateFile none\n")
	}
	if settings.certificateFilesSet {
		for _, certificateFile := range settings.certificateFiles {
			if err := writeValue("CertificateFile", certificateFile); err != nil {
				return "", fmt.Errorf("invalid selected SSH certificate file")
			}
		}
	}
	if settings.identityAgentSet {
		if err := writeValue("IdentityAgent", settings.identityAgent); err != nil {
			return "", fmt.Errorf("invalid selected SSH identity agent")
		}
	}
	if settings.identitiesOnlySet {
		value := "no"
		if settings.identitiesOnly {
			value = "yes"
		}
		fmt.Fprintf(&contents, "  IdentitiesOnly %s\n", value)
	}
	optionNames := make([]string, 0, len(settings.openSSHOptions))
	for name := range settings.openSSHOptions {
		optionNames = append(optionNames, name)
	}
	sort.Strings(optionNames)
	for _, name := range optionNames {
		directive, supported := pinnedOpenSSHConfigOptionNames[name]
		if !supported {
			return "", fmt.Errorf("selected SSH profile contains an unsupported OpenSSH option")
		}
		value := settings.openSSHOptions[name]
		if name == "sendenv" {
			patterns, err := splitOpenSSHConfigWords(value)
			if err != nil {
				return "", fmt.Errorf("invalid selected SendEnv patterns")
			}
			for _, pattern := range patterns {
				if err := writeValue(directive, pattern); err != nil {
					return "", fmt.Errorf("invalid selected SendEnv pattern")
				}
			}
			continue
		}
		if err := writeValue(directive, value); err != nil {
			return "", fmt.Errorf("invalid selected OpenSSH option value")
		}
	}

	file, err := os.CreateTemp("", ".nexss-ops-ssh-resolve-*.conf")
	if err != nil {
		return "", fmt.Errorf("create temporary SSH profile resolver config")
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
		return "", fmt.Errorf("secure temporary SSH profile resolver config")
	}
	if _, err := io.WriteString(file, contents.String()); err != nil {
		_ = file.Close()
		return "", fmt.Errorf("write temporary SSH profile resolver config")
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("close temporary SSH profile resolver config")
	}
	removeOnError = false
	return path, nil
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
		optionName := strings.ToLower(key)
		if resolved.allOptions == nil {
			resolved.allOptions = make(map[string][]string)
		}
		resolved.allOptions[optionName] = append(resolved.allOptions[optionName], value)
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
			if _, supported := pinnedOpenSSHConfigOptionNames[optionName]; supported {
				if resolved.openSSHOptions == nil {
					resolved.openSSHOptions = make(map[string]string)
				}
				if optionName == "sendenv" && resolved.openSSHOptions[optionName] != "" {
					resolved.openSSHOptions[optionName] += " " + value
				} else {
					resolved.openSSHOptions[optionName] = value
				}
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
	base, baseErr := resolveOpenSSHConfigAlias(ctx, config.HostAlias, sshPath)
	if baseErr == nil && resolvedOpenSSHConfigMatchesPin(base, config) {
		return nil
	}
	choices, err := listOpenSSHConfigAliasChoices()
	if err != nil {
		if baseErr != nil {
			return baseErr
		}
		return err
	}
	for _, choice := range choices {
		if choice.alias == config.HostAlias && choice.selectorSHA256 != "" {
			resolved, err := resolveComposedOpenSSHConfigAliasChoice(ctx, choice, sshPath)
			if err == nil && resolvedOpenSSHConfigMatchesPin(resolved, config) {
				return nil
			}
		}
	}
	if baseErr != nil {
		return baseErr
	}
	return fmt.Errorf("OpenSSH settings for alias %q changed since this target was saved; run nexssops target and save the profile again before using it", config.HostAlias)
}

func resolvedOpenSSHConfigMatchesPin(resolved resolvedOpenSSHConfig, config VPSSSHConfig) bool {
	return resolved.fingerprint == config.ConfigSHA256 && resolved.hostname == config.Host && resolved.user == config.User && resolved.port == config.Port && slices.Equal(resolved.identityFiles, config.IdentityFiles) && slices.Equal(resolved.certificateFiles, config.CertificateFiles) && resolved.identityAgent == config.IdentityAgent && resolved.identitiesOnly == config.IdentitiesOnly && maps.Equal(resolved.openSSHOptions, config.OpenSSHOptions)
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
	hostPattern := config.HostAlias
	if hostPattern == "" {
		hostPattern = "*"
	}
	fmt.Fprintf(&contents, "Host %s\n", hostPattern)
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
	if config.HostAlias != "" || config.IdentityFile != "" {
		contents.WriteString("  IdentityFile none\n  CertificateFile none\n")
	}
	identityFiles := slices.Clone(config.IdentityFiles)
	if config.HostAlias == "" && config.IdentityFile != "" {
		identityFiles = append(identityFiles, config.IdentityFile)
	}
	for _, identityFile := range identityFiles {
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
		if config.HostAlias != "" {
			contents.WriteString("  IdentitiesOnly no\n")
		} else if config.IdentityFile != "" {
			contents.WriteString("  IdentitiesOnly yes\n")
		}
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
		if name == "sendenv" {
			patterns, err := splitOpenSSHConfigWords(value)
			if err != nil || len(patterns) == 0 {
				return "", fmt.Errorf("invalid pinned SendEnv patterns")
			}
			quotedPatterns := make([]string, 0, len(patterns))
			for _, pattern := range patterns {
				quoted, err := openSSHConfigValue(pattern)
				if err != nil {
					return "", fmt.Errorf("invalid pinned SendEnv pattern")
				}
				quotedPatterns = append(quotedPatterns, quoted)
			}
			fmt.Fprintf(&contents, "  %s %s\n", pinnedOpenSSHConfigOptionNames[name], strings.Join(quotedPatterns, " "))
			continue
		}
		quoted, err := openSSHConfigValue(value)
		if err != nil {
			return "", fmt.Errorf("invalid pinned OpenSSH option value")
		}
		fmt.Fprintf(&contents, "  %s %s\n", pinnedOpenSSHConfigOptionNames[name], quoted)
	}
	for _, option := range pinnedOpenSSHPolicyOptions {
		fmt.Fprintf(&contents, "  %s %s\n", option.name, option.value)
	}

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
