package project

import (
	"bytes"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

const postgresBackupServiceName = "nexssops-backup"

var postgresConnectionOptionName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func postgresBackupServiceFile(connectionString string) ([]byte, error) {
	options, err := parsePostgresConnectionString(connectionString)
	if err != nil {
		return nil, fmt.Errorf("PostgreSQL connection string is invalid or unsupported")
	}
	if _, hasService := options["service"]; hasService {
		return nil, fmt.Errorf("PostgreSQL service-name connection strings are not supported for backup")
	}

	keys := make([]string, 0, len(options))
	for key, value := range options {
		if !postgresConnectionOptionName.MatchString(key) || key == "service" || strings.ContainsAny(value, "\x00\r\n") || strings.TrimRight(value, " \t") != value {
			return nil, fmt.Errorf("PostgreSQL connection string is invalid or unsupported")
		}
		if len(key)+1+len(value)+1 >= 1023 { // Include the line-ending byte consumed by libpq.
			return nil, fmt.Errorf("PostgreSQL connection string is invalid or unsupported")
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var serviceFile bytes.Buffer
	serviceFile.WriteString("[" + postgresBackupServiceName + "]\n")
	for _, key := range keys {
		serviceFile.WriteString(key)
		serviceFile.WriteByte('=')
		serviceFile.WriteString(options[key])
		serviceFile.WriteByte('\n')
	}
	return serviceFile.Bytes(), nil
}

func postgresBackupServiceFileRedactions(serviceFile []byte) []string {
	if len(serviceFile) == 0 {
		return nil
	}

	contents := string(serviceFile)
	values := []string{contents}
	for _, line := range strings.Split(contents, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "[") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		_, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		values = append(values, value)
		values = appendConnectionParts(values, value)
	}
	return values
}

func parsePostgresConnectionString(connectionString string) (map[string]string, error) {
	if connectionString == "" || strings.ContainsAny(connectionString, "\x00\r\n") {
		return nil, fmt.Errorf("invalid connection string")
	}
	if strings.HasPrefix(connectionString, "postgres://") || strings.HasPrefix(connectionString, "postgresql://") {
		return parsePostgresURI(connectionString)
	}
	if strings.Contains(connectionString, "=") {
		return parsePostgresKeywordConnectionString(connectionString)
	}
	return map[string]string{"dbname": connectionString}, nil
}

func parsePostgresURI(connectionString string) (map[string]string, error) {
	parsed, err := url.Parse(connectionString)
	if err != nil || parsed.Opaque != "" || parsed.Fragment != "" || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return nil, fmt.Errorf("invalid URI")
	}
	options := make(map[string]string)
	if parsed.User != nil {
		if user := parsed.User.Username(); user != "" {
			options["user"] = user
		}
		if password, present := parsed.User.Password(); present && password != "" {
			options["password"] = password
		}
	}
	if parsed.Host != "" {
		hosts, ports, err := parsePostgresURIHosts(parsed.Host)
		if err != nil {
			return nil, err
		}
		options["host"] = strings.Join(hosts, ",")
		if len(ports) > 0 && ports[0] != "" {
			options["port"] = strings.Join(ports, ",")
		}
	}
	if escapedPath := strings.TrimPrefix(parsed.EscapedPath(), "/"); escapedPath != "" {
		databaseName, err := url.PathUnescape(escapedPath)
		if err != nil {
			return nil, fmt.Errorf("invalid database name")
		}
		options["dbname"] = databaseName
	}
	for _, parameter := range strings.Split(parsed.RawQuery, "&") {
		if parameter == "" {
			continue
		}
		key, value, found := strings.Cut(parameter, "=")
		if !found || key == "" {
			return nil, fmt.Errorf("invalid URI parameter")
		}
		key, err = url.PathUnescape(key)
		if err != nil {
			return nil, fmt.Errorf("invalid URI parameter")
		}
		value, err = url.PathUnescape(value)
		if err != nil {
			return nil, fmt.Errorf("invalid URI parameter")
		}
		options[key] = value
	}
	return options, nil
}

func parsePostgresURIHosts(authority string) ([]string, []string, error) {
	parts := make([]string, 0, 1)
	start := 0
	bracketed := false
	for index, char := range authority {
		switch char {
		case '[':
			if bracketed {
				return nil, nil, fmt.Errorf("invalid URI host")
			}
			bracketed = true
		case ']':
			if !bracketed {
				return nil, nil, fmt.Errorf("invalid URI host")
			}
			bracketed = false
		case ',':
			if !bracketed {
				parts = append(parts, authority[start:index])
				start = index + 1
			}
		}
	}
	if bracketed {
		return nil, nil, fmt.Errorf("invalid URI host")
	}
	parts = append(parts, authority[start:])

	hosts := make([]string, 0, len(parts))
	ports := make([]string, 0, len(parts))
	hasPort := false
	for _, part := range parts {
		host, port, portPresent, err := parsePostgresURIHost(part)
		if err != nil {
			return nil, nil, err
		}
		if host == "" {
			return nil, nil, fmt.Errorf("invalid URI host")
		}
		if len(hosts) > 0 && portPresent != hasPort {
			return nil, nil, fmt.Errorf("mixed URI host and port forms are unsupported")
		}
		if len(hosts) == 0 {
			hasPort = portPresent
		}
		hosts = append(hosts, host)
		if portPresent {
			ports = append(ports, port)
		}
	}
	if hasPort {
		return hosts, ports, nil
	}
	return hosts, nil, nil
}

func parsePostgresURIHost(authority string) (string, string, bool, error) {
	var host, port string
	portPresent := false
	if strings.HasPrefix(authority, "[") {
		closingBracket := strings.IndexByte(authority, ']')
		if closingBracket <= 1 {
			return "", "", false, fmt.Errorf("invalid IPv6 URI host")
		}
		host = authority[1:closingBracket]
		remainder := authority[closingBracket+1:]
		if remainder != "" {
			if !strings.HasPrefix(remainder, ":") || len(remainder) == 1 {
				return "", "", false, fmt.Errorf("invalid URI port")
			}
			port = remainder[1:]
			portPresent = true
		}
	} else {
		colon := strings.LastIndexByte(authority, ':')
		if colon >= 0 {
			if strings.Contains(authority[:colon], ":") || colon == len(authority)-1 {
				return "", "", false, fmt.Errorf("invalid URI host")
			}
			host, port, portPresent = authority[:colon], authority[colon+1:], true
		} else {
			host = authority
		}
	}
	var err error
	host, err = url.PathUnescape(host)
	if err != nil {
		return "", "", false, fmt.Errorf("invalid URI host")
	}
	if portPresent {
		port, err = url.PathUnescape(port)
		if err != nil {
			return "", "", false, fmt.Errorf("invalid URI port")
		}
	}
	return host, port, portPresent, nil
}

func parsePostgresKeywordConnectionString(connectionString string) (map[string]string, error) {
	options := make(map[string]string)
	for index := 0; index < len(connectionString); {
		for index < len(connectionString) && isPostgresDSNWhitespace(connectionString[index]) {
			index++
		}
		if index == len(connectionString) {
			break
		}

		keyStart := index
		for index < len(connectionString) && !isPostgresDSNWhitespace(connectionString[index]) && connectionString[index] != '=' {
			index++
		}
		key := connectionString[keyStart:index]
		for index < len(connectionString) && isPostgresDSNWhitespace(connectionString[index]) {
			index++
		}
		if key == "" || index == len(connectionString) || connectionString[index] != '=' {
			return nil, fmt.Errorf("invalid keyword connection string")
		}
		index++
		for index < len(connectionString) && isPostgresDSNWhitespace(connectionString[index]) {
			index++
		}

		var value strings.Builder
		if index < len(connectionString) && connectionString[index] == '\'' {
			index++
			closed := false
			for index < len(connectionString) {
				char := connectionString[index]
				index++
				if char == '\\' {
					if index == len(connectionString) {
						return nil, fmt.Errorf("invalid quoted keyword value")
					}
					value.WriteByte(connectionString[index])
					index++
					continue
				}
				if char == '\'' {
					closed = true
					break
				}
				value.WriteByte(char)
			}
			if !closed || (index < len(connectionString) && !isPostgresDSNWhitespace(connectionString[index])) {
				return nil, fmt.Errorf("invalid quoted keyword value")
			}
		} else {
			for index < len(connectionString) && !isPostgresDSNWhitespace(connectionString[index]) {
				if connectionString[index] == '\\' {
					index++
					if index == len(connectionString) {
						return nil, fmt.Errorf("invalid escaped keyword value")
					}
				}
				value.WriteByte(connectionString[index])
				index++
			}
		}
		options[key] = value.String()
	}
	if len(options) == 0 {
		return nil, fmt.Errorf("empty keyword connection string")
	}
	return options, nil
}

func isPostgresDSNWhitespace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\n' || value == '\r'
}
