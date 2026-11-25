package database

import (
	"bufio"
	"io"
	"path/filepath"
	"strings"
)

// PostgreSQL quotes protect hashes from comment parsing. Read simple scalar
// assignments only; includes and the running server's overrides are not resolved.
func parsePostgresConfig(reader io.Reader, path string) (map[string]string, parsedPaths, error) {
	settings := make(map[string]string)
	paths := parsedPaths{}
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		key, value, ok := postgresSetting(scanner.Text())
		if !ok {
			continue
		}
		if isInteresting("postgresql", key) {
			settings[key] = value
		}
		if value == "" {
			continue
		}
		if strings.Contains(key, "data_directory") || key == "datadir" || key == "dbpath" || key == "path" || key == "dir" {
			paths.data = append(paths.data, resolve(filepath.Dir(path), value))
		}
		if (strings.Contains(key, "log") || strings.Contains(key, "journal")) && strings.Contains(value, "/") {
			paths.logs = append(paths.logs, resolve(filepath.Dir(path), value))
		}
	}
	return settings, paths, scanner.Err()
}

func postgresSetting(line string) (string, string, bool) {
	line = strings.Trim(line, " \t\r")
	end := 0
	for end < len(line) && postgresNameByte(line[end], end == 0) {
		end++
	}
	if end == 0 {
		return "", "", false
	}
	// These bytes extend an unquoted token. Without a delimiter the first
	// token is not an option name, even if its suffix resembles a number.
	if end < len(line) && strings.ContainsRune("-./:", rune(line[end])) {
		return "", "", false
	}
	key := strings.ToLower(line[:end])
	value := strings.TrimLeft(line[end:], " \t\r")
	if strings.HasPrefix(value, "=") {
		value = strings.TrimLeft(value[1:], " \t\r")
	}
	if value == "" || value[0] == '#' {
		return "", "", false
	}
	if value[0] == '\'' {
		decoded, ok := postgresQuoted(value)
		return key, decoded, ok
	}
	value = strings.Trim(strings.SplitN(value, "#", 2)[0], " \t\r")
	if value == "" {
		return "", "", false
	}
	return key, value, postgresUnquoted(value)
}

// Keep the upstream token boundaries: an unquoted string starts with a
// letter, while numbers may have a sign and integer values may have units.
func postgresUnquoted(value string) bool {
	if postgresNameByte(value[0], true) {
		for index := 1; index < len(value); index++ {
			if !postgresNameByte(value[index], false) && !strings.ContainsRune("-._:/", rune(value[index])) {
				return false
			}
		}
		return true
	}
	number := value
	if number[0] == '+' || number[0] == '-' {
		number = number[1:]
	}
	if number == "" {
		return false
	}
	// Integer units are alphabetic and follow decimal or hexadecimal digits.
	end := 0
	base := 10
	if strings.HasPrefix(number, "0x") {
		base, end = 16, 2
	}
	start := end
	for end < len(number) && (number[end] >= '0' && number[end] <= '9' || base == 16 && (number[end] >= 'a' && number[end] <= 'f' || number[end] >= 'A' && number[end] <= 'F')) {
		end++
	}
	if end > start {
		units := number[end:]
		valid := true
		for index := range units {
			if !(units[index] >= 'a' && units[index] <= 'z' || units[index] >= 'A' && units[index] <= 'Z') {
				valid = false
			}
		}
		if valid {
			return true
		}
	}
	// Real tokens require a decimal point and permit a decimal exponent.
	end = 0
	for end < len(number) && number[end] >= '0' && number[end] <= '9' {
		end++
	}
	if end == len(number) || number[end] != '.' {
		return false
	}
	digits := end
	end++
	start = end
	for end < len(number) && number[end] >= '0' && number[end] <= '9' {
		end++
	}
	if digits+end-start == 0 {
		return false
	}
	if end == len(number) {
		return true
	}
	if number[end] != 'e' && number[end] != 'E' {
		return false
	}
	end++
	if end < len(number) && (number[end] == '+' || number[end] == '-') {
		end++
	}
	start = end
	for end < len(number) && number[end] >= '0' && number[end] <= '9' {
		end++
	}
	return end > start && end == len(number)
}

func postgresNameByte(char byte, first bool) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char == '_' || char >= 128 || (!first && char >= '0' && char <= '9')
}

// Match guc-file.l's single-quoted escape decoding: doubled quotes, common
// control escapes, up to three octal digits, and literal escaped characters.
func postgresQuoted(value string) (string, bool) {
	var decoded strings.Builder
	for index := 1; index < len(value); index++ {
		char := value[index]
		switch char {
		case '\'':
			if index+1 < len(value) && value[index+1] == '\'' {
				decoded.WriteByte('\'')
				index++
				continue
			}
			tail := strings.Trim(value[index+1:], " \t\r")
			return decoded.String(), tail == "" || strings.HasPrefix(tail, "#")
		case '\\':
			index++
			if index >= len(value) {
				return "", false
			}
			char = value[index]
			switch char {
			case 'b':
				char = '\b'
			case 'f':
				char = '\f'
			case 'n':
				char = '\n'
			case 'r':
				char = '\r'
			case 't':
				char = '\t'
			default:
				if char >= '0' && char <= '7' {
					octal := int(char - '0')
					for count := 1; count < 3 && index+1 < len(value) && value[index+1] >= '0' && value[index+1] <= '7'; count++ {
						index++
						octal = octal*8 + int(value[index]-'0')
					}
					char = byte(octal)
				}
			}
		}
		// NUL would be truncated by a C string; never guess its path prefix.
		if char == 0 {
			return "", false
		}
		decoded.WriteByte(char)
	}
	return "", false
}
