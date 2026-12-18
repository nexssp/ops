package project

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxOperationLogEntries      = 25
	maxOperationLogFileBytes    = 320 << 10
	maxOperationLogCommandBytes = 32 << 10
	maxOperationLogErrorBytes   = 8 << 10
	maxOperationLogOutputBytes  = 48 << 10
	maxOperationLogCaptureBytes = 1 << 20
	operationLogDirectoryPerm   = 0o700
	operationLogFilePerm        = 0o600
)

var (
	operationLogIDPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[a-f0-9]{16}$`)
	connectionURIPattern  = regexp.MustCompile(`(?i)\b(?:postgres(?:ql)?|mysql|mariadb|redis|rediss|mongodb(?:\+srv)?|amqp|amqps|https?|ssh|sftp)://[^\s"'<>]+`)
	privateHostPattern    = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+(?:internal|local|lan|private|home\.arpa)\b`)
	ipv4Pattern           = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
	ipv6CandidatePattern  = regexp.MustCompile(`(?i)[0-9a-f:]{2,}(?:%[a-z0-9_.-]+)?`)
	secretAssignmentRE    = regexp.MustCompile(`(?i)(\b[[:alnum:]_-]*(?:password|passwd|pwd|token|secret|api[_-]?key|access[_-]?key|client[_-]?secret)\b\s*(?:[:=]\s*|\s+))(?:'(?:\\.|[^'])*'|"(?:\\.|[^"])*"|[^\s,;"']+)`)
	endpointAssignmentRE  = regexp.MustCompile(`(?i)(\b[[:alnum:]_-]*(?:host|hostname|hostaddr|port|dbname|database|user|username|service|passfile|sslcert|sslkey|sslrootcert|sslpassword|endpoint|url|dsn)\b\s*=\s*)(?:'(?:\\.|[^'])*'|"(?:\\.|[^"])*"|[^\s,;"']+)`)
	authorizationHeaderRE = regexp.MustCompile(`(?i)(\bauthorization\s*:\s*)(?:(?:bearer|basic)\s+)?[^\s,;]+`)
	bearerTokenRE         = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]+=*`)
	sshFingerprintRE      = regexp.MustCompile(`(?i)SHA256:[A-Za-z0-9+/=]+`)
	sensitiveArgumentRE   = regexp.MustCompile(`(?i)[[:alnum:]_-]*(?:password|passwd|pwd|token|secret|api[-_]?key|access[-_]?key|credential|authorization|private[-_]?key)`)
)

// OperationLogEntry contains one bounded, sanitized failed command execution.
type OperationLogEntry struct {
	ID                  string    `json:"id"`
	Time                time.Time `json:"time"`
	Operation           string    `json:"operation"`
	Command             string    `json:"command"`
	Error               string    `json:"error"`
	Stdout              string    `json:"stdout,omitempty"`
	Stderr              string    `json:"stderr,omitempty"`
	OutputOmittedReason string    `json:"output_omitted_reason,omitempty"`
	Truncated           bool      `json:"truncated,omitempty"`
}

// OperationLogSummary is the small, safe subset shown by `nexssops log`.
type OperationLogSummary struct {
	ID        string
	Time      time.Time
	Operation string
	Command   string
}

// OperationLogStore stores diagnostic logs outside the project tree.
type OperationLogStore struct {
	directory string
}

type operationLogContextKey struct{}

func withOperationLogName(ctx context.Context, name string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, operationLogContextKey{}, name)
}

func operationLogName(ctx context.Context, fallback string) string {
	if ctx != nil {
		if name, ok := ctx.Value(operationLogContextKey{}).(string); ok && name != "" {
			return name
		}
	}
	return fallback
}

func newDefaultVPSReleaseDriver() *VPSReleaseDriver {
	store, err := NewDefaultOperationLogStore()
	return &VPSReleaseDriver{operationLogs: store, operationLogInitErr: err}
}

func (driver *VPSReleaseDriver) persistOperationFailure(ctx context.Context, cause error, entry OperationLogEntry, redactions []string) error {
	if cause == nil || driver == nil {
		return cause
	}
	if driver.operationLogs == nil {
		if driver.operationLogInitErr != nil {
			return errors.Join(cause, fmt.Errorf("Local diagnostic log unavailable; resolve the user configuration directory: %w", driver.operationLogInitErr))
		}
		return cause
	}
	if entry.Operation == "" {
		entry.Operation = operationLogName(ctx, "command execution")
	}
	if entry.Error == "" {
		entry.Error = cause.Error()
	}
	id, err := driver.operationLogs.record(entry, redactions)
	if err != nil {
		if id != "" {
			return errors.Join(cause, fmt.Errorf("Diagnostic log saved: nexssops log %s; log retention cleanup failed: %w", id, err))
		}
		return errors.Join(cause, fmt.Errorf("Local diagnostic log could not be saved; check config-directory permissions and free space: %w", err))
	}
	return fmt.Errorf("%w\nDiagnostic log: nexssops log %s", cause, id)
}

func (driver *VPSReleaseDriver) recordSSHCommandFailure(ctx context.Context, program string, sshConfig VPSSSHConfig, environment map[string]string, trailingInput []byte, privateInputRedactions []string, stdout, stderr []byte, truncated bool, cause error) error {
	redactions := operationLogRedactionValues(environment, sshConfig)
	redactions = append(redactions, privateInputRedactions...)
	entry := OperationLogEntry{
		Operation: operationLogName(ctx, "remote SSH command"),
		Command:   program,
		Error:     cause.Error(),
		Truncated: truncated,
	}
	if len(trailingInput) > 0 && len(privateInputRedactions) == 0 {
		entry.OutputOmittedReason = "Output omitted because the command received private input on stdin."
	} else {
		entry.Stdout = string(stdout)
		entry.Stderr = string(stderr)
	}
	return driver.persistOperationFailure(ctx, cause, entry, redactions)
}

// NewOperationLogStore constructs a store at an explicit absolute path.
func NewOperationLogStore(directory string) (*OperationLogStore, error) {
	if !filepath.IsAbs(directory) {
		return nil, fmt.Errorf("operation log directory must be absolute")
	}
	return &OperationLogStore{directory: filepath.Clean(directory)}, nil
}

// NewDefaultOperationLogStore uses the user's NexssOPS configuration directory.
func NewDefaultOperationLogStore() (*OperationLogStore, error) {
	configDirectory, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("resolve user configuration directory: %w", err)
	}
	return NewOperationLogStore(filepath.Join(configDirectory, "nexss", "ops", "logs"))
}

// List returns available logs newest first. An absent log directory is an empty list.
func (store *OperationLogStore) List() ([]OperationLogSummary, error) {
	if store == nil {
		return nil, fmt.Errorf("operation log store is unavailable")
	}
	if _, err := store.inspectDirectory(); errors.Is(err, os.ErrNotExist) {
		return []OperationLogSummary{}, nil
	} else if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(store.directory)
	if err != nil {
		return nil, fmt.Errorf("read operation log directory: %w", err)
	}
	logs := make([]OperationLogSummary, 0, len(entries))
	for _, item := range entries {
		id := strings.TrimSuffix(item.Name(), ".json")
		if !strings.HasSuffix(item.Name(), ".json") || !operationLogIDPattern.MatchString(id) {
			continue
		}
		entry, err := store.Read(id)
		if err != nil {
			return nil, fmt.Errorf("read operation log %s: %w", id, err)
		}
		logs = append(logs, OperationLogSummary{
			ID:        entry.ID,
			Time:      entry.Time,
			Operation: entry.Operation,
			Command:   firstLine(entry.Command),
		})
	}
	sort.Slice(logs, func(i, j int) bool {
		if logs[i].Time.Equal(logs[j].Time) {
			return logs[i].ID > logs[j].ID
		}
		return logs[i].Time.After(logs[j].Time)
	})
	return logs, nil
}

// Read returns one log by its generated ID.
func (store *OperationLogStore) Read(id string) (OperationLogEntry, error) {
	if store == nil || !operationLogIDPattern.MatchString(id) {
		return OperationLogEntry{}, fmt.Errorf("invalid operation log ID")
	}
	if _, err := store.inspectDirectory(); err != nil {
		return OperationLogEntry{}, err
	}
	path := filepath.Join(store.directory, id+".json")
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return OperationLogEntry{}, fmt.Errorf("operation log %q was not found", id)
		}
		return OperationLogEntry{}, fmt.Errorf("inspect operation log %q: %w", id, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return OperationLogEntry{}, fmt.Errorf("operation log must be a regular non-symlink file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return OperationLogEntry{}, fmt.Errorf("operation log permissions must be 0600 or stricter")
	}
	if info.Size() > maxOperationLogFileBytes {
		return OperationLogEntry{}, fmt.Errorf("operation log exceeds the size limit")
	}

	file, err := os.Open(path)
	if err != nil {
		return OperationLogEntry{}, fmt.Errorf("open operation log %q: %w", id, err)
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil {
		return OperationLogEntry{}, fmt.Errorf("inspect opened operation log %q: %w", id, err)
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return OperationLogEntry{}, fmt.Errorf("operation log changed while opening")
	}
	if runtime.GOOS != "windows" && openedInfo.Mode().Perm()&0o077 != 0 {
		return OperationLogEntry{}, fmt.Errorf("operation log permissions must be 0600 or stricter")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxOperationLogFileBytes+1))
	if err != nil {
		clear(data)
		return OperationLogEntry{}, fmt.Errorf("read operation log %q: %w", id, err)
	}
	if len(data) > maxOperationLogFileBytes {
		clear(data)
		return OperationLogEntry{}, fmt.Errorf("operation log exceeds the size limit")
	}
	defer clear(data)

	var entry OperationLogEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return OperationLogEntry{}, fmt.Errorf("decode operation log %q: %w", id, err)
	}
	if entry.ID != id || !operationLogIDPattern.MatchString(entry.ID) || entry.Time.IsZero() || entry.Operation == "" || entry.Command == "" {
		return OperationLogEntry{}, fmt.Errorf("operation log is malformed")
	}
	if len(entry.Operation) > 1024 || len(entry.Command) > maxOperationLogCommandBytes || len(entry.Error) > maxOperationLogErrorBytes || len(entry.Stdout) > maxOperationLogOutputBytes || len(entry.Stderr) > maxOperationLogOutputBytes || len(entry.OutputOmittedReason) > 1024 {
		return OperationLogEntry{}, fmt.Errorf("operation log contains a field over its size limit")
	}
	entry.Operation = cleanDiagnosticText(entry.Operation)
	entry.Command = cleanDiagnosticText(entry.Command)
	entry.Error = cleanDiagnosticText(entry.Error)
	entry.Stdout = cleanDiagnosticText(entry.Stdout)
	entry.Stderr = cleanDiagnosticText(entry.Stderr)
	entry.OutputOmittedReason = cleanDiagnosticText(entry.OutputOmittedReason)
	return entry, nil
}

// Latest returns the newest available log, if one exists.
func (store *OperationLogStore) Latest() (OperationLogEntry, error) {
	logs, err := store.List()
	if err != nil {
		return OperationLogEntry{}, err
	}
	if len(logs) == 0 {
		return OperationLogEntry{}, fmt.Errorf("no operation logs were found")
	}
	return store.Read(logs[0].ID)
}

func (store *OperationLogStore) record(entry OperationLogEntry, redactions []string) (string, error) {
	if store == nil {
		return "", fmt.Errorf("operation log store is unavailable")
	}
	if entry.Time.IsZero() {
		entry.Time = time.Now().UTC()
	} else {
		entry.Time = entry.Time.UTC()
	}
	id, err := newOperationLogID(entry.Time)
	if err != nil {
		return "", fmt.Errorf("create operation log ID: %w", err)
	}
	entry.ID = id
	entry.Operation, _ = boundedRedactedText(entry.Operation, redactions, 1024, false)
	var wasTruncated bool
	entry.Command, wasTruncated = boundedRedactedText(entry.Command, redactions, maxOperationLogCommandBytes, false)
	entry.Truncated = entry.Truncated || wasTruncated
	entry.Error, wasTruncated = boundedRedactedText(entry.Error, redactions, maxOperationLogErrorBytes, true)
	entry.Truncated = entry.Truncated || wasTruncated
	entry.Stdout, wasTruncated = boundedRedactedText(entry.Stdout, redactions, maxOperationLogOutputBytes, true)
	entry.Truncated = entry.Truncated || wasTruncated
	entry.Stderr, wasTruncated = boundedRedactedText(entry.Stderr, redactions, maxOperationLogOutputBytes, true)
	entry.Truncated = entry.Truncated || wasTruncated
	entry.OutputOmittedReason, _ = boundedRedactedText(entry.OutputOmittedReason, redactions, 1024, false)
	if entry.Operation == "" {
		entry.Operation = "command execution"
	}
	if entry.Command == "" {
		entry.Command = "[command text unavailable]"
	}

	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode bounded operation log: %w", err)
	}
	if len(data) > maxOperationLogFileBytes {
		return "", fmt.Errorf("encoded operation log exceeds the size limit")
	}
	defer clear(data)
	if err := store.write(id, data); err != nil {
		return "", err
	}
	if err := store.prune(); err != nil {
		return id, err
	}
	return id, nil
}

func (store *OperationLogStore) write(id string, data []byte) (writeErr error) {
	if err := store.ensureDirectory(); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(store.directory, ".operation-log-*.tmp")
	if err != nil {
		return fmt.Errorf("create operation log: %w", err)
	}
	temporaryPath := temporary.Name()
	defer func() {
		if err := os.Remove(temporaryPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			cleanupErr := fmt.Errorf("remove temporary operation log: %w", err)
			if writeErr == nil {
				writeErr = cleanupErr
			} else {
				writeErr = errors.Join(writeErr, cleanupErr)
			}
		}
	}()
	if err := temporary.Chmod(operationLogFilePerm); err != nil {
		return errors.Join(fmt.Errorf("protect operation log: %w", err), closeTemporaryOperationLog(temporary))
	}
	written, err := temporary.Write(data)
	if err != nil {
		return errors.Join(fmt.Errorf("write operation log: %w", err), closeTemporaryOperationLog(temporary))
	}
	if written != len(data) {
		return errors.Join(fmt.Errorf("write operation log: %w", io.ErrShortWrite), closeTemporaryOperationLog(temporary))
	}
	if err := temporary.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync operation log: %w", err), closeTemporaryOperationLog(temporary))
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close operation log: %w", err)
	}
	finalPath := filepath.Join(store.directory, id+".json")
	if _, err := os.Lstat(finalPath); err == nil {
		return fmt.Errorf("operation log ID already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect operation log destination: %w", err)
	}
	if err := os.Rename(temporaryPath, finalPath); err != nil {
		return fmt.Errorf("publish operation log: %w", err)
	}
	return nil
}

func closeTemporaryOperationLog(file *os.File) error {
	if err := file.Close(); err != nil {
		return fmt.Errorf("close temporary operation log: %w", err)
	}
	return nil
}

func (store *OperationLogStore) ensureDirectory() error {
	if err := os.MkdirAll(store.directory, operationLogDirectoryPerm); err != nil {
		return fmt.Errorf("create private operation log directory: %w", err)
	}
	info, err := os.Lstat(store.directory)
	if err != nil {
		return fmt.Errorf("inspect operation log directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("operation log path must be a directory, not a symlink")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(store.directory, operationLogDirectoryPerm); err != nil {
			return fmt.Errorf("protect operation log directory: %w", err)
		}
		info, err = os.Lstat(store.directory)
		if err != nil {
			return fmt.Errorf("inspect secured operation log directory: %w", err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("operation log directory permissions must be 0700 or stricter")
		}
	}
	return nil
}

func (store *OperationLogStore) inspectDirectory() (os.FileInfo, error) {
	info, err := os.Lstat(store.directory)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, os.ErrNotExist
		}
		return nil, fmt.Errorf("inspect operation log directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("operation log path must be a directory, not a symlink")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("operation log directory permissions must be 0700 or stricter")
	}
	return info, nil
}

func (store *OperationLogStore) prune() error {
	entries, err := os.ReadDir(store.directory)
	if err != nil {
		return fmt.Errorf("read operation log directory for retention: %w", err)
	}
	type file struct {
		path    string
		modTime time.Time
	}
	files := make([]file, 0, len(entries))
	for _, entry := range entries {
		id := strings.TrimSuffix(entry.Name(), ".json")
		if !strings.HasSuffix(entry.Name(), ".json") || !operationLogIDPattern.MatchString(id) {
			continue
		}
		info, err := os.Lstat(filepath.Join(store.directory, entry.Name()))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("inspect operation log %q for retention: %w", id, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, file{path: filepath.Join(store.directory, entry.Name()), modTime: info.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].modTime.Before(files[j].modTime) })
	for len(files) > maxOperationLogEntries {
		if err := os.Remove(files[0].path); err != nil {
			return fmt.Errorf("remove expired operation log %q: %w", filepath.Base(files[0].path), err)
		}
		files = files[1:]
	}
	return nil
}

func newOperationLogID(at time.Time) (string, error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return at.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(random[:]), nil
}

func boundedRedactedText(text string, redactions []string, limit int, keepTail bool) (string, bool) {
	text = redactOperationLogText(text, redactions)
	if len(text) <= limit {
		return text, false
	}
	marker := "[earlier output omitted]\n"
	if !keepTail {
		marker = "\n[command truncated]"
	}
	if len(marker) >= limit {
		return marker[:limit], true
	}
	remaining := limit - len(marker)
	if keepTail {
		start := len(text) - remaining
		for start < len(text) && !utf8.RuneStart(text[start]) {
			start++
		}
		return marker + text[start:], true
	}
	end := remaining
	for end > 0 && end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + marker, true
}

func redactOperationLogText(text string, redactions []string) string {
	text = strings.ToValidUTF8(text, "�")
	text = connectionURIPattern.ReplaceAllString(text, "[connection URI redacted]")
	text = authorizationHeaderRE.ReplaceAllString(text, "$1[redacted]")
	text = bearerTokenRE.ReplaceAllString(text, "Bearer [redacted]")
	text = secretAssignmentRE.ReplaceAllString(text, "$1[redacted]")
	text = endpointAssignmentRE.ReplaceAllString(text, "$1[redacted]")
	text = privateHostPattern.ReplaceAllString(text, "[private host]")
	text = ipv4Pattern.ReplaceAllStringFunc(text, func(candidate string) string {
		ip := net.ParseIP(candidate)
		if ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()) {
			return "[private address]"
		}
		return candidate
	})
	text = ipv6CandidatePattern.ReplaceAllStringFunc(text, func(candidate string) string {
		address, _, _ := strings.Cut(candidate, "%")
		ip := net.ParseIP(address)
		if ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()) {
			return "[private address]"
		}
		return candidate
	})
	text = sshFingerprintRE.ReplaceAllString(text, "SHA256:[fingerprint redacted]")

	values := append([]string(nil), redactions...)
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	for _, value := range values {
		if value == "" {
			continue
		}
		if len(value) <= 2 {
			text = replaceShortExactValue(text, value)
			continue
		}
		text = strings.ReplaceAll(text, value, "[configured value redacted]")
	}
	return cleanDiagnosticText(text)
}

func replaceShortExactValue(text, value string) string {
	start := 0
	for {
		index := strings.Index(text[start:], value)
		if index < 0 {
			return text
		}
		index += start
		end := index + len(value)
		leftOK := index == 0 || !isIdentifierByte(text[index-1])
		rightOK := end == len(text) || !isIdentifierByte(text[end])
		if leftOK && rightOK {
			text = text[:index] + "[configured value redacted]" + text[end:]
			start = index + len("[configured value redacted]")
		} else {
			start = end
		}
		if start >= len(text) {
			return text
		}
	}
}

func isIdentifierByte(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= '0' && value <= '9' || value == '_'
}

func cleanDiagnosticText(text string) string {
	return strings.Map(func(char rune) rune {
		if unicode.IsControl(char) && char != '\n' && char != '\t' {
			return ' '
		}
		return char
	}, strings.ToValidUTF8(text, "�"))
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func operationLogRedactionValues(environment map[string]string, sshConfig VPSSSHConfig) []string {
	values := make([]string, 0, len(environment)+10)
	for _, value := range environment {
		values = append(values, value)
		values = appendConnectionParts(values, value)
	}
	values = append(values,
		sshConfig.Host,
		sshConfig.User,
		sshConfig.HostAlias,
		sshConfig.IdentityFile,
		sshConfig.KnownHostsFile,
		sshConfig.IdentityAgent,
	)
	values = append(values, sshConfig.IdentityFiles...)
	values = append(values, sshConfig.CertificateFiles...)
	for key, value := range sshConfig.OpenSSHOptions {
		switch strings.ToLower(key) {
		case "hostname", "user", "port", "proxyjump", "proxycommand", "hostkeyalias", "identityfile", "certificatefile", "identityagent":
			values = append(values, value)
		}
	}
	if sshConfig.Port > 0 {
		values = append(values, fmt.Sprint(sshConfig.Port))
	}
	return values
}

func appendConnectionParts(values []string, value string) []string {
	if strings.Contains(value, "://") {
		parsed, err := url.Parse(value)
		if err == nil {
			values = append(values, parsed.Host, parsed.Hostname(), parsed.Port())
			if parsed.User != nil {
				values = append(values, parsed.User.Username())
				if password, ok := parsed.User.Password(); ok {
					values = append(values, password)
				}
			}
			for key, queryValues := range parsed.Query() {
				if isOperationLogConnectionKey(key) {
					values = append(values, queryValues...)
				}
			}
		}
	}
	for _, match := range endpointAssignmentRE.FindAllStringSubmatch(value, -1) {
		if len(match) > 1 {
			parts := strings.SplitN(match[0], "=", 2)
			if len(parts) == 2 {
				values = append(values, strings.Trim(strings.TrimSpace(parts[1]), `"'`))
			}
		}
	}
	return values
}

func isOperationLogConnectionKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "host", "hostname", "hostaddr", "port", "dbname", "database", "user", "username", "service", "passfile", "password", "passwd", "pwd", "token", "secret", "api_key", "apikey", "access_key", "accesskey", "client_secret", "sslcert", "sslkey", "sslrootcert", "sslpassword":
		return true
	default:
		return false
	}
}

func formatCommandArguments(arguments, redactions []string) string {
	if len(arguments) == 0 {
		return "[command unavailable]"
	}
	cleaned := make([]string, len(arguments))
	redactNext := false
	for index, argument := range arguments {
		if redactNext {
			cleaned[index] = "[argument redacted]"
			redactNext = false
			continue
		}
		cleaned[index] = redactOperationLogText(argument, redactions)
		if sensitiveArgumentRE.MatchString(strings.TrimLeft(argument, "-")) && index+1 < len(arguments) && !strings.Contains(argument, "=") {
			redactNext = true
		}
		if key, _, found := strings.Cut(argument, "="); found && sensitiveArgumentRE.MatchString(strings.TrimLeft(key, "-")) {
			cleaned[index] = key + "=[argument redacted]"
		}
	}
	quoted := make([]string, len(cleaned))
	for index, argument := range cleaned {
		quoted[index] = fmt.Sprintf("%q", argument)
	}
	return strings.Join(quoted, " ")
}

func environmentRedactionValues(values map[string]string) []string {
	redactions := make([]string, 0, len(values)+len(os.Environ()))
	for _, value := range values {
		redactions = append(redactions, value)
		redactions = appendConnectionParts(redactions, value)
	}
	for _, item := range os.Environ() {
		if _, value, ok := strings.Cut(item, "="); ok {
			redactions = append(redactions, value)
			redactions = appendConnectionParts(redactions, value)
		}
	}
	return redactions
}

type diagnosticCaptureBuffer struct {
	data      []byte
	limit     int
	truncated bool
}

func (buffer *diagnosticCaptureBuffer) Write(data []byte) (int, error) {
	written := len(data)
	if buffer.limit <= 0 {
		if written > 0 {
			buffer.truncated = true
		}
		return written, nil
	}
	if len(data) >= buffer.limit {
		if len(data) > buffer.limit || len(buffer.data) > 0 {
			buffer.truncated = true
		}
		buffer.data = append(buffer.data[:0], data[len(data)-buffer.limit:]...)
		return written, nil
	}
	if overflow := len(buffer.data) + len(data) - buffer.limit; overflow > 0 {
		copy(buffer.data, buffer.data[overflow:])
		buffer.data = buffer.data[:len(buffer.data)-overflow]
		buffer.truncated = true
	}
	buffer.data = append(buffer.data, data...)
	return written, nil
}
