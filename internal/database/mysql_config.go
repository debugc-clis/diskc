package database

import (
	"bufio"
	"io"
	"path/filepath"
	"strings"
)

// Read common server-group scalar observations, not the service's effective
// configuration. Includes, version/suffix groups and option prefixes are not
// resolved. Relative paths retain the config-directory discovery convention.
func parseMySQLConfig(reader io.Reader, path string) (map[string]string, parsedPaths, error) {
	settings := make(map[string]string)
	paths := parsedPaths{}
	base := filepath.Dir(path)
	serverGroup := false
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		line := strings.Trim(scanner.Text(), " \t\r\n\v\f")
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			// Any group boundary ends the previous scope, even if unsupported.
			serverGroup = mysqlServerGroup(line)
			continue
		}
		if !serverGroup {
			continue
		}
		key, value, ok := mysqlScalar(line)
		if !ok {
			continue
		}
		if isInteresting("mysql", key) {
			settings[key] = value
		}
		if value == "" {
			continue
		}
		switch key {
		case "datadir":
			paths.data = append(paths.data, resolve(base, value))
		case "log_error", "general_log_file", "slow_query_log_file", "log_bin", "log_bin_index", "relay_log", "relay_log_index":
			if strings.Contains(value, "/") {
				paths.logs = append(paths.logs, resolve(base, value))
			}
		}
	}
	return settings, paths, scanner.Err()
}

func mysqlServerGroup(line string) bool {
	end := strings.IndexByte(line, ']')
	if end < 0 || strings.ContainsRune(line, 0) {
		return false
	}
	tail := strings.Trim(line[end+1:], " \t\r\n\v\f")
	if tail != "" && tail[0] != '#' {
		return false
	}
	// Group matching is case insensitive; option matching below is not.
	group := []byte(strings.TrimRight(line[1:end], " \t\r\n\v\f"))
	for index, char := range group {
		if char >= 'A' && char <= 'Z' {
			group[index] = char + ('a' - 'A')
		}
	}
	switch string(group) {
	case "mysqld", "server", "mariadb", "mariadbd", "client-server":
		return true
	}
	return false
}

func mysqlScalar(line string) (string, string, bool) {
	if strings.ContainsRune(line, 0) {
		return "", "", false
	}
	// MySQL and MariaDB my_default remove # comments with quote/backslash
	// tracking before decoding escapes. Backslashes outside quotes do not
	// protect # or quotes. Semicolons only start whole-line comments.
	quote := byte(0)
	escape := false
	for index := 0; index < len(line); index++ {
		char := line[index]
		if (char == '\'' || char == '"') && !escape {
			if quote == 0 {
				quote = char
			} else if quote == char {
				quote = 0
			}
		}
		if quote == 0 && char == '#' {
			line = line[:index]
			break
		}
		escape = quote != 0 && char == '\\' && !escape
	}
	if quote != 0 {
		return "", "", false
	}
	parts := strings.SplitN(line, "=", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	key := strings.Trim(parts[0], " \t\r\n\v\f")
	if key == "" {
		return "", "", false
	}
	for _, char := range []byte(key) {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-') {
			return "", "", false
		}
	}
	key = strings.ReplaceAll(key, "-", "_")
	value := strings.Trim(parts[1], " \t\r\n\v\f")
	if value != "" && (value[0] == '\'' || value[0] == '"') {
		if len(value) < 2 || value[len(value)-1] != value[0] {
			return "", "", false
		}
		quote = value[0]
		value = value[1 : len(value)-1]
	} else {
		quote = 0
	}
	var decoded strings.Builder
	for index := 0; index < len(value); index++ {
		char := value[index]
		if char == '\\' && index+1 < len(value) {
			index++
			switch value[index] {
			case 'n':
				char = '\n'
			case 't':
				char = '\t'
			case 'r':
				char = '\r'
			case 'b':
				char = '\b'
			case 's':
				char = ' '
			case '\\', '\'', '"':
				char = value[index]
			default:
				decoded.WriteByte('\\')
				char = value[index]
			}
		} else if char == '\'' || char == '"' {
			// Mixed/concatenated quote forms are outside this scalar subset.
			if quote == 0 || char == quote {
				return "", "", false
			}
		}
		decoded.WriteByte(char)
	}
	return key, decoded.String(), true
}
