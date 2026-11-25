package database

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/debugc-clis/diskc/internal/disk"
	"github.com/debugc-clis/diskc/internal/textfmt"
)

func TestPostgresConfigQuotedScalars(t *testing.T) {
	for _, test := range []struct{ value, want string }{
		{"'/srv/pg#blue' # tail", "/srv/pg#blue"},
		{"'  /srv/pg #blue  '#tail", "  /srv/pg #blue  "},
		{"'/srv/it''s #blue'", "/srv/it's #blue"},
		{`'/srv/it\'s #blue'`, "/srv/it's #blue"},
		{`'/srv/back\\slash\#blue'`, `/srv/back\slash#blue`},
		{`'/srv/\141\12\1\777\x41'`, "/srv/a\n\x01\xffx41"},
		{`'/srv/line\n\r\t\b\f\033'`, "/srv/line\n\r\t\b\f\x1b"},
	} {
		t.Run(test.value, func(t *testing.T) {
			settings, paths, err := parseConfigReader(strings.NewReader("DATA_DIRECTORY = "+test.value+"\n"), "/etc/pg.conf", "postgresql")
			if err != nil || settings["data_directory"] != test.want || !reflect.DeepEqual(paths.data, []string{resolve("/etc", test.want)}) {
				t.Fatalf("wrong decoded setting/path: settings=%q paths=%q err=%v; want %q", settings, paths.data, err, test.want)
			}
		})
	}
	content := "PORT 5432 # port\nshared_buffers = 128MB\narchive_mode=on\nlog_directory './logs#blue'\n"
	settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/pg.conf", "postgresql")
	if err != nil || settings["port"] != "5432" || settings["shared_buffers"] != "128MB" || settings["archive_mode"] != "on" || !reflect.DeepEqual(paths.logs, []string{"/etc/logs#blue"}) {
		t.Fatalf("simple assignments lost: settings=%v paths=%+v err=%v", settings, paths, err)
	}
}

func TestPostgresConfigMalformedLinesDoNotInventPaths(t *testing.T) {
	for _, value := range []string{
		"'/wrong#missing", "'/wrong' trailing", "'/wrong' = '/other'", `"/wrong"`,
		"/wrong", "./wrong", "++/wrong", "foo+bar", "'bad\\'", "", "# only comment", "+-1.0", "--1.0", "1.0.0", "1_0.0", "0x1.fp2", ".", "-.", ".e2",
		"'bad\x00path'", `'bad\000path'`, "'bad'\v# invalid whitespace", "foo bar",
	} {
		t.Run(value, func(t *testing.T) {
			content := "data_directory = " + value + "\nlog_directory = " + value + "\nport = 5432\n"
			settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/pg.conf", "postgresql")
			if err != nil || len(paths.data) != 0 || len(paths.logs) != 0 || len(settings) != 1 || settings["port"] != "5432" {
				t.Fatalf("invented observations or lost later line: settings=%q paths=%+v err=%v", settings, paths, err)
			}
		})
	}
	settings, paths, err := parseConfigReader(strings.NewReader("data_directory = ''\nlog_directory = ''\n"), "/etc/pg.conf", "postgresql")
	if err != nil || len(settings) != 2 || len(paths.data) != 0 || len(paths.logs) != 0 {
		t.Fatalf("empty values invented config-parent paths: settings=%q paths=%+v err=%v", settings, paths, err)
	}
	for _, line := range []string{"data_directory-1", "data_directory.1", "data_directory/path", "data_directory:path"} {
		settings, paths, err := parseConfigReader(strings.NewReader(line+"\n"), "/etc/pg.conf", "postgresql")
		if err != nil || len(settings) != 0 || len(paths.data) != 0 {
			t.Fatalf("missing delimiter invented setting/path from %q: settings=%q paths=%+v err=%v", line, settings, paths, err)
		}
	}
}

func TestPostgresConfigQuotedPathsReachRun(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data#blue's space")
	wrong := filepath.Join(root, "data")
	log := filepath.Join(root, "log#blue's space")
	for _, path := range []string{data, wrong, log, filepath.Join(root, "log")} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(root, "postgresql.conf")
	content := "data_directory = 'data#blue''s space' # correct data\nlog_directory = './log#blue''s space' # log only\narchive_command = 'line\\n\\033#blue'\n"
	if err := os.WriteFile(config, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	defs := []definition{{Engine: "postgresql", ConfigGlobs: []string{config}}}
	getInstances := func() []Instance { return discoverInstances(defs, nil, parseConfig) }
	instances := getInstances()
	if len(instances) != 1 || !reflect.DeepEqual(instances[0].DataPaths, []string{data}) || !reflect.DeepEqual(instances[0].LogPaths, []string{log}) {
		t.Fatalf("wrong discovery despite existing truncated targets: %+v", instances)
	}
	oldDiscover, oldUsage, oldScan := discover, filesystemUsage, scan
	oldMeasure, oldAttribute := measureGrowthGroups, attributeWriters
	t.Cleanup(func() {
		discover, filesystemUsage, scan = oldDiscover, oldUsage, oldScan
		measureGrowthGroups, attributeWriters = oldMeasure, oldAttribute
	})
	discover = getInstances
	var scanned []string
	filesystemUsage = func(path string) (disk.Filesystem, error) {
		if path != data {
			t.Fatalf("non-data root received capacity check: %q", path)
		}
		return disk.Filesystem{Path: path, Device: 1}, nil
	}
	scan = func(path string, _ uint64, _, _ int) ([]disk.File, []disk.Directory, disk.ScanScope, []string, error) {
		scanned = append(scanned, path)
		return nil, nil, disk.ScanScope{Root: path}, nil, nil
	}
	measureGrowthGroups = func([][]disk.File, []*disk.Filesystem, time.Duration) error { return nil }
	attributeWriters = func([]disk.File) []string { return nil }
	var output, stderr bytes.Buffer
	if err := Run([]string{"--sample", "0"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Database: postgresql", "Data paths\n  " + data, "Log paths\n  " + log, "Filesystem: " + data, textfmt.Safe("line\n\x1b#blue")} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing %q in text: %s", want, output.String())
		}
	}
	if strings.ContainsAny(output.String(), "\x1b\r") || strings.Contains(output.String(), "Filesystem: "+log) {
		t.Fatalf("unsafe output or log scan: %q", output.String())
	}
	output.Reset()
	if err := Run([]string{"--sample", "0", "--json"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	var decoded []Instance
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || !reflect.DeepEqual(decoded[0].DataPaths, []string{data}) || !reflect.DeepEqual(decoded[0].LogPaths, []string{log}) || !reflect.DeepEqual(decoded[0].Settings, instances[0].Settings) || decoded[0].Settings["archive_command"] != "line\n\x1b#blue" || len(decoded[0].Filesystems) != 1 || decoded[0].Filesystems[0].Path != data {
		t.Fatalf("lost JSON path/setting fidelity: %s", output.String())
	}
	if !reflect.DeepEqual(scanned, []string{data, data}) {
		t.Fatalf("wrong scan roots: %q", scanned)
	}
}

func TestPostgresConfigReadFailuresKeepQuotedPrefix(t *testing.T) {
	prefix := "data_directory = '/srv/pg#blue'\nlog_directory = '/logs/pg#blue'\nport = 5432\n"
	for _, test := range []struct {
		name   string
		reader io.Reader
		want   error
	}{
		{"io", io.MultiReader(strings.NewReader(prefix), failedConfigReader{syscall.EIO}), syscall.EIO},
		{"long_line", strings.NewReader(prefix + strings.Repeat("x", bufio.MaxScanTokenSize)), bufio.ErrTooLong},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings, paths, err := parseConfigReader(test.reader, "/etc/pg.conf", "postgresql")
			if !errors.Is(err, test.want) || settings["port"] != "5432" || settings["data_directory"] != "/srv/pg#blue" || !reflect.DeepEqual(paths.data, []string{"/srv/pg#blue"}) || !reflect.DeepEqual(paths.logs, []string{"/logs/pg#blue"}) {
				t.Fatalf("lost prefix/error: settings=%q paths=%+v err=%v", settings, paths, err)
			}
		})
	}
}
