package database

import (
	"bufio"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

// MongoDB's common block mappings need their section names: a systemLog.path
// is a log file, while storage.dbPath is a data directory. This deliberately
// does not implement YAML collections, expansion, aliases, or block scalars.
func parseMongoConfig(reader io.Reader, path string) (map[string]string, parsedPaths, error) {
	type section struct {
		indent  int
		key     string
		blocked bool
	}
	settings := make(map[string]string)
	paths := parsedPaths{}
	var stack []section
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		raw := scanner.Text()
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " "))
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		if len(stack) > 0 && stack[len(stack)-1].blocked {
			continue
		}
		// An unsupported construct also blocks its children, so a mapping-like
		// line inside a sequence or multiline scalar cannot become a path.
		stack = append(stack, section{indent: indent, blocked: true})
		if strings.Contains(raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))], "\t") || (len(stack) == 1 && indent != 0) {
			continue
		}
		key, value, found := strings.Cut(line, ":")
		if !found || !mongoKey(key) || (value != "" && value[0] != ' ' && value[0] != '\t') {
			continue
		}
		value = strings.TrimSpace(value)
		current := &stack[len(stack)-1]
		current.key = key
		if value == "" || strings.HasPrefix(value, "#") {
			current.blocked = false
			continue
		}
		value, ok := mongoScalar(value)
		if !ok {
			continue
		}
		keys := make([]string, len(stack))
		for index, section := range stack {
			keys[index] = section.key
		}
		qualified := strings.Join(keys, ".")
		if isInteresting("mongodb", qualified) {
			settings[qualified] = value
		}
		if value == "" {
			continue
		}
		switch qualified {
		case "storage.dbPath":
			paths.data = append(paths.data, resolve(filepath.Dir(path), value))
		case "systemLog.path":
			paths.logs = append(paths.logs, resolve(filepath.Dir(path), value))
		}
	}
	return settings, paths, scanner.Err()
}

func mongoKey(key string) bool {
	if key == "" {
		return false
	}
	for _, char := range key {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-') {
			return false
		}
	}
	return true
}

// Accept simple single-line scalar strings and comments, leaving unsupported
// YAML values unobserved rather than turning their syntax into a filename.
func mongoScalar(value string) (string, bool) {
	if value[0] == '\'' || value[0] == '"' {
		quote := value[0]
		for index := 1; index < len(value); index++ {
			if quote == '"' && value[index] == '\\' {
				// Go's decoder also accepts octal escapes, which YAML does
				// not. Skip them instead of guessing a different filename.
				if index+1 < len(value) && value[index+1] >= '0' && value[index+1] <= '7' {
					return "", false
				}
				index++
				continue
			}
			if value[index] != quote {
				continue
			}
			if quote == '\'' && index+1 < len(value) && value[index+1] == '\'' {
				index++
				continue
			}
			tail := strings.TrimSpace(value[index+1:])
			if tail != "" && !strings.HasPrefix(tail, "#") {
				return "", false
			}
			if quote == '\'' {
				return strings.ReplaceAll(value[1:index], "''", "'"), true
			}
			decoded, err := strconv.Unquote(value[:index+1])
			return decoded, err == nil
		}
		return "", false
	}
	if strings.ContainsRune("{}[]*&!|>?%@`", rune(value[0])) {
		return "", false
	}
	for index := range value {
		if value[index] == '#' && index > 0 && (value[index-1] == ' ' || value[index-1] == '\t') {
			value = strings.TrimSpace(value[:index])
			break
		}
	}
	if value == "" || value == "~" || strings.EqualFold(value, "null") || strings.Contains(value, ": ") {
		return "", false
	}
	return value, true
}
