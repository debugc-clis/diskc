package database

import (
	"bufio"
	"io"
	"path/filepath"
	"strings"
)

// Read scalar observations using Redis's config.c / sdssplitargs token rules.
// Includes, multi-argument directives and the service's working directory are
// not resolved. Relative paths retain the config-directory discovery convention.
func parseRedisConfig(reader io.Reader, path string) (map[string]string, parsedPaths, error) {
	settings := make(map[string]string)
	paths := parsedPaths{}
	base := filepath.Dir(path)
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		line := strings.Trim(scanner.Text(), " \t\r\n")
		if line == "" || line[0] == '#' {
			continue
		}
		args, ok := redisScalarArgs(line)
		if !ok {
			continue
		}
		key, value := redisDirective(args[0]), args[1]
		if isInteresting("redis", key) {
			settings[key] = value
		}
		if value == "" {
			continue
		}
		switch key {
		case "dir":
			paths.data = append(paths.data, resolve(base, value))
		case "logfile":
			if strings.Contains(value, "/") {
				paths.logs = append(paths.logs, resolve(base, value))
			}
		}
	}
	return settings, paths, scanner.Err()
}

// Only two-token scalar lines are usable here. Redis does not recognize an
// inline # comment: hashes are ordinary token bytes, including outside quotes.
func redisScalarArgs(line string) ([]string, bool) {
	if strings.ContainsRune(line, 0) {
		return nil, false
	}
	args := make([]string, 0, 2)
	for index := 0; index < len(line); {
		for index < len(line) && redisSpace(line[index]) {
			index++
		}
		if index == len(line) {
			break
		}
		if len(args) == 2 {
			return nil, false
		}
		var token strings.Builder
		quote := byte(0)
		done := false
		for !done {
			if index == len(line) {
				if quote != 0 {
					return nil, false
				}
				break
			}
			char := line[index]
			index++
			if quote != 0 {
				switch {
				case char == quote:
					if index < len(line) && !redisSpace(line[index]) {
						return nil, false
					}
					done = true
				case char == '\\' && index < len(line) && (quote == '"' || line[index] == '\''):
					char = line[index]
					index++
					if quote == '"' {
						switch char {
						case 'x':
							if index+1 < len(line) {
								high, highOK := redisHex(line[index])
								low, lowOK := redisHex(line[index+1])
								if highOK && lowOK {
									char = high*16 + low
									index += 2
								}
							}
						case 'n':
							char = '\n'
						case 'r':
							char = '\r'
						case 't':
							char = '\t'
						case 'b':
							char = '\b'
						case 'a':
							char = '\a'
						}
					}
					// C path consumers can truncate NUL; never guess the prefix.
					if char == 0 {
						return nil, false
					}
					token.WriteByte(char)
				default:
					token.WriteByte(char)
				}
				continue
			}
			switch char {
			case ' ', '\t', '\r', '\n':
				done = true
			case '\'', '"':
				quote = char
			default:
				token.WriteByte(char)
			}
		}
		args = append(args, token.String())
	}
	return args, len(args) == 2 && args[0] != ""
}

// Redis uses C isspace between tokens and after closing quotes, but only the
// explicit space/tab/CR/LF cases above terminate an unquoted token.
func redisSpace(char byte) bool {
	return char == ' ' || char == '\t' || char == '\r' || char == '\n' || char == '\v' || char == '\f'
}

func redisDirective(value string) string {
	key := []byte(value)
	for index, char := range key {
		if char >= 'A' && char <= 'Z' {
			key[index] = char + ('a' - 'A')
		}
	}
	return string(key)
}

func redisHex(char byte) (byte, bool) {
	switch {
	case char >= '0' && char <= '9':
		return char - '0', true
	case char >= 'a' && char <= 'f':
		return char - 'a' + 10, true
	case char >= 'A' && char <= 'F':
		return char - 'A' + 10, true
	default:
		return 0, false
	}
}
