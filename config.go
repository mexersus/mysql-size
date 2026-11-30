package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

type clientOptions struct {
	user     string
	password string
	port     string
	tls      bool
}

func applyCredentialFlags(options *clientOptions, provided map[string]bool, user, password string, tls bool) {
	if provided["user"] {
		options.user = user
	}
	if provided["password"] {
		options.password = password
	}
	if provided["tls"] {
		options.tls = tls
	}
}

func loadOptions(path string, lookup func(string) (string, bool)) (clientOptions, error) {
	options := clientOptions{user: "root", port: "3306"}
	file, err := os.Open(path)
	if err != nil && !os.IsNotExist(err) {
		return options, fmt.Errorf("open MySQL client configuration: %w", err)
	}
	if err == nil {
		defer file.Close()
		if err := parseClientFile(file, &options); err != nil {
			return options, err
		}
	}
	if value, exists := lookup("MYSQL_USER"); exists {
		options.user = value
	}
	if value, exists := lookup("MYSQL_PWD"); exists {
		options.password = value
	}
	if value, exists := lookup("MYSQL_TLS"); exists && value != "" {
		if value != "true" && value != "false" {
			return options, fmt.Errorf("MYSQL_TLS must be true or false (default: false)")
		}
		options.tls = value == "true"
	}
	port, err := strconv.Atoi(options.port)
	if err != nil || port < 1 || port > 65535 {
		return options, fmt.Errorf("MySQL client configuration port must be between 1 and 65535")
	}
	return options, nil
}

// Only the shared [client] authentication and TCP port settings are used.
// The target is always prompted for, and TLS is controlled by -tls/MYSQL_TLS.
func parseClientFile(input io.Reader, options *clientOptions) error {
	scanner := bufio.NewScanner(input)
	inClient := false
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "!include") {
			return fmt.Errorf("MySQL client configuration line %d: !include/!includedir directives are not supported", lineNumber)
		}
		if strings.HasPrefix(line, "[") {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				return fmt.Errorf("MySQL client configuration line %d: invalid section", lineNumber)
			}
			inClient = strings.TrimSpace(line[1:end]) == "client"
			continue
		}
		if !inClient {
			continue
		}
		key, raw, found := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if key != "user" && key != "password" && key != "port" {
			continue
		}
		if !found {
			return fmt.Errorf("MySQL client configuration line %d: expected an option value", lineNumber)
		}
		value, err := clientValue(raw)
		if err != nil {
			// Never include the raw line or option value in errors.
			return fmt.Errorf("MySQL client configuration line %d: invalid quoted value", lineNumber)
		}
		switch key {
		case "user":
			options.user = value
		case "password":
			options.password = value
		case "port":
			options.port = value
		}
	}
	if scanner.Err() != nil {
		return fmt.Errorf("could not read MySQL client configuration")
	}
	return nil
}

func clientValue(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	var result strings.Builder
	var quote byte
	if len(raw) > 0 && (raw[0] == '\'' || raw[0] == '"') {
		quote = raw[0]
		raw = raw[1:]
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == '\\' && i+1 < len(raw) {
			i++
			switch raw[i] {
			case 'b':
				result.WriteByte('\b')
			case 't':
				result.WriteByte('\t')
			case 'n':
				result.WriteByte('\n')
			case 'r':
				result.WriteByte('\r')
			case 's':
				result.WriteByte(' ')
			case '\\', '\'', '"':
				result.WriteByte(raw[i])
			default:
				result.WriteByte('\\')
				result.WriteByte(raw[i])
			}
			continue
		}
		if quote != 0 && c == quote {
			rest := strings.TrimSpace(raw[i+1:])
			if rest != "" && !strings.HasPrefix(rest, "#") {
				return "", fmt.Errorf("unexpected characters after quote")
			}
			return result.String(), nil
		}
		if quote == 0 && c == '#' {
			break
		}
		result.WriteByte(c)
	}
	if quote != 0 {
		return "", fmt.Errorf("unclosed quote")
	}
	return strings.TrimSpace(result.String()), nil
}
