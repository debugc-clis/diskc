package database

import (
	"bufio"
	"encoding/xml"
	"fmt"
	"io"
	"path/filepath"
	"strings"
)

const (
	clickHouseMaxDepth       = 128
	clickHouseMaxScalarBytes = 64 * 1024
	clickHouseMaxTokenBytes  = 128 * 1024
)

// Limit individual XML tokens before encoding/xml allocates their full text.
// Implementing io.ByteReader also prevents the decoder from buffering past the
// current token budget. The underlying reader has a fixed-size buffer.
type clickHouseTokenReader struct {
	reader *bufio.Reader
	left   int
}

func (reader *clickHouseTokenReader) ReadByte() (byte, error) {
	if reader.left == 0 {
		return 0, fmt.Errorf("ClickHouse XML token exceeds %d bytes", clickHouseMaxTokenBytes)
	}
	reader.left--
	return reader.reader.ReadByte()
}

func (reader *clickHouseTokenReader) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	if reader.left == 0 {
		return 0, fmt.Errorf("ClickHouse XML token exceeds %d bytes", clickHouseMaxTokenBytes)
	}
	if len(buffer) > reader.left {
		buffer = buffer[:reader.left]
	}
	count, err := reader.reader.Read(buffer)
	reader.left -= count
	return count, err
}

type clickHouseElement struct {
	name    string
	blocked bool
	child   bool
	key     string
	value   strings.Builder
}

// Read literal scalar observations, not ClickHouse's effective configuration.
// The server merges fragments and can replace whole subtrees from other sources;
// any attributed/namespaced subtree is therefore deliberately left unresolved.
func parseClickHouseConfig(reader io.Reader, path string) (map[string]string, parsedPaths, error) {
	settings := make(map[string]string)
	paths := parsedPaths{}
	buffered := bufio.NewReader(reader)
	// encoding/xml exposes a UTF-8 encoding marker as character data. XML
	// permits it only at the start, before any declaration or whitespace.
	if prefix, _ := buffered.Peek(3); string(prefix) == "\xef\xbb\xbf" {
		_, _ = buffered.Discard(3)
	}
	input := &clickHouseTokenReader{reader: buffered}
	decoder := xml.NewDecoder(input)
	var elements []clickHouseElement
	rootSeen := false
	for {
		input.left = clickHouseMaxTokenBytes
		token, err := decoder.Token()
		if err == io.EOF {
			if !rootSeen {
				return settings, paths, fmt.Errorf("ClickHouse XML has no root element")
			}
			return settings, paths, nil
		}
		if err != nil {
			return settings, paths, err
		}
		switch token := token.(type) {
		case xml.StartElement:
			if len(elements) == clickHouseMaxDepth {
				return settings, paths, fmt.Errorf("ClickHouse XML depth exceeds %d elements", clickHouseMaxDepth)
			}
			blocked := token.Name.Space != "" || len(token.Attr) != 0
			if len(elements) == 0 {
				if rootSeen {
					return settings, paths, fmt.Errorf("ClickHouse XML has multiple root elements")
				}
				rootSeen = true
				if token.Name.Local != "clickhouse" && token.Name.Local != "yandex" {
					return settings, paths, fmt.Errorf("unsupported ClickHouse XML root %q", token.Name.Local)
				}
			} else {
				parent := &elements[len(elements)-1]
				parent.child = true
				blocked = blocked || parent.blocked
			}
			element := clickHouseElement{name: token.Name.Local, blocked: blocked}
			if !blocked {
				element.key = clickHouseSettingKey(elements, token.Name.Local)
			}
			elements = append(elements, element)
		case xml.CharData:
			if len(elements) == 0 {
				if strings.TrimSpace(string(token)) != "" {
					return settings, paths, fmt.Errorf("ClickHouse XML has text outside its root element")
				}
				continue
			}
			element := &elements[len(elements)-1]
			if element.key != "" && !element.child {
				if len(token) > clickHouseMaxScalarBytes-element.value.Len() {
					return settings, paths, fmt.Errorf("ClickHouse XML scalar %s exceeds %d bytes", element.key, clickHouseMaxScalarBytes)
				}
				element.value.Write(token)
			}
		case xml.EndElement:
			element := &elements[len(elements)-1]
			if element.key != "" && !element.child {
				value := strings.TrimSpace(element.value.String())
				settings[element.key] = value
				if value != "" {
					switch element.key {
					case "path":
						paths.data = append(paths.data, resolve(filepath.Dir(path), value))
					case "logger.log", "logger.errorlog":
						if strings.Contains(value, "/") {
							paths.logs = append(paths.logs, resolve(filepath.Dir(path), value))
						}
					}
				}
			}
			elements = elements[:len(elements)-1]
		case xml.ProcInst, xml.Directive:
			// A processing instruction or directive embedded in a setting is
			// not an observed literal scalar. Comments and CDATA are ordinary
			// XML content and are handled without flattening child elements.
			if len(elements) > 0 {
				elements[len(elements)-1].child = true
			}
		}
	}
}

func clickHouseSettingKey(parents []clickHouseElement, name string) string {
	if len(parents) == 1 {
		switch name {
		case "path", "tmp_path", "user_files_path", "format_schema_path", "access_control_path",
			"http_port", "https_port", "tcp_port", "tcp_port_secure", "interserver_http_port", "interserver_https_port":
			return name
		}
	}
	if len(parents) == 2 && parents[1].name == "logger" {
		switch name {
		case "log", "errorlog", "level", "size", "count":
			return "logger." + name
		}
	}
	return ""
}
