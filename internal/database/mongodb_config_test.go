package database

import (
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
)

func TestMongoConfigNestedPathRolesReachRun(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data #1")
	log := filepath.Join(root, "mongod #1.log")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("log evidence"), 0o644); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, "mongod.conf")
	content := `storage:
  dbPath: 'data #1' # selected data root
  journal:
    enabled: true
systemLog:
  destination: file
  path: "mongod #1.log" # selected log file
  logAppend: true
net:
  port: 27017
  path: ./unrelated
`
	if err := os.WriteFile(config, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	defs := []definition{{Engine: "mongodb", ConfigGlobs: []string{config}}}
	getInstances := func() []Instance { return discoverInstances(defs, nil, parseConfig) }
	instances := getInstances()
	if len(instances) != 1 || !reflect.DeepEqual(instances[0].DataPaths, []string{data}) || !reflect.DeepEqual(instances[0].LogPaths, []string{log}) {
		t.Fatalf("wrong discovered MongoDB path roles: %+v", instances)
	}
	settings := instances[0].Settings
	for key, want := range map[string]string{"storage.dbPath": "data #1", "systemLog.path": "mongod #1.log", "systemLog.logAppend": "true", "net.port": "27017", "net.path": "./unrelated"} {
		if settings[key] != want {
			t.Fatalf("setting %s = %q, want %q; all=%v", key, settings[key], want, settings)
		}
	}
	if _, found := settings["path"]; found {
		t.Fatalf("flattened path setting remains: %v", settings)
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
			t.Fatalf("non-data path received capacity check: %q", path)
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
	for _, want := range []string{"Database: mongodb", "storage.dbPath", "systemLog.path", "Data paths\n  " + data, "Log paths\n  " + log, "Filesystem: " + data} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing %q in text output: %s", want, output.String())
		}
	}
	if strings.Contains(output.String(), "Filesystem: "+log) {
		t.Fatalf("log file reported as data filesystem: %s", output.String())
	}
	output.Reset()
	if err := Run([]string{"--sample", "0", "--json"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	var decoded []Instance
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || !reflect.DeepEqual(decoded[0].DataPaths, []string{data}) || !reflect.DeepEqual(decoded[0].LogPaths, []string{log}) || !reflect.DeepEqual(decoded[0].Settings, settings) || len(decoded[0].Filesystems) != 1 || decoded[0].Filesystems[0].Path != data {
		t.Fatalf("wrong JSON path roles/settings: %s", output.String())
	}
	if !reflect.DeepEqual(scanned, []string{data, data}) {
		t.Fatalf("wrong scan roots: %v", scanned)
	}
}

func TestMongoConfigSectionBoundariesAndUnsupportedValues(t *testing.T) {
	for _, test := range []struct{ name, content string }{
		{"other_sections", "auditLog:\n  path: /audit.log\nother:\n  dbPath: /wrong\n  path: /wrong\ndbPath: /wrong\npath: /wrong\n"},
		{"nested_same_names", "other:\n  storage:\n    dbPath: /wrong\nstorage:\n  engine:\n    dbPath: /wrong\nsystemLog:\n  component:\n    path: /wrong\n"},
		{"scalar_parent", "storage: /not-a-map\n  dbPath: /wrong\nsystemLog: false\n  path: /wrong\n"},
		{"unsupported_parents", "storage: &anchor\n  dbPath: /wrong\nsystemLog: {path: /wrong}\n  path: /wrong\n"},
		{"block_scalar", "storage: |\n  dbPath: /wrong\nsystemLog: >\n  path: /wrong\n"},
		{"sequence", "storage:\n  - dbPath: /wrong\n    dbPath: /wrong\nsystemLog:\n  - path: /wrong\n    path: /wrong\n"},
		{"tab_indentation", "storage:\n\tdbPath: /wrong\nsystemLog:\n\tpath: /wrong\n"},
		{"unsupported_scalars", "storage:\n  dbPath: *alias\nsystemLog:\n  path: !tag /wrong\n"},
		{"null_empty_values", "storage:\n  dbPath: null\nsystemLog:\n  path: ''\n"},
		{"quoted_garbage", "storage:\n  dbPath: '/wrong' trailing\nsystemLog:\n  path: \"/wrong\n"},
		{"non_yaml_octal_escapes", "storage:\n  dbPath: \"/wrong\\141\"\nsystemLog:\n  path: \"/wrong\\142\"\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// A later independent mapping must still be processed normally.
			content := test.content + "storage:\n  # comment does not reset the parent\n\n  dbPath: /correct\nsystemLog:\n    path: /correct.log\n"
			_, paths, err := parseConfigReader(strings.NewReader(content), "/etc/mongod.conf", "mongodb")
			if err != nil || !reflect.DeepEqual(paths.data, []string{"/correct"}) || !reflect.DeepEqual(paths.logs, []string{"/correct.log"}) {
				t.Fatalf("invented path or lost valid section: %+v, %v", paths, err)
			}
		})
	}
}

func TestMongoConfigQuotedScalarsAndComments(t *testing.T) {
	for _, test := range []struct{ value, want string }{
		{"'/data/it''s #1' # comment", "/data/it's #1"},
		{`"/data/quote\" #1" # comment`, "/data/quote\" #1"},
		{`"/data/line\n\u001b"`, "/data/line\n\x1b"},
		{"/data/hash#1 # comment", "/data/hash#1"},
		{"/data/plain path", "/data/plain path"},
	} {
		t.Run(test.value, func(t *testing.T) {
			_, paths, err := parseConfigReader(strings.NewReader("storage:\n  dbPath: "+test.value+"\n"), "/etc/mongod.conf", "mongodb")
			if err != nil || !reflect.DeepEqual(paths.data, []string{test.want}) {
				t.Fatalf("wrong scalar path: %+v, %v; want %q", paths, err, test.want)
			}
		})
	}
}

func TestMongoConfigReadFailurePreservesQualifiedPrefix(t *testing.T) {
	content := "storage:\n  dbPath: /srv/mongodb\nsystemLog:\n  path: /var/log/mongod.log\n"
	reader := io.MultiReader(strings.NewReader(content), failedConfigReader{syscall.EIO})
	settings, paths, err := parseConfigReader(reader, "/etc/mongod.conf", "mongodb")
	if !errors.Is(err, syscall.EIO) || settings["storage.dbPath"] != "/srv/mongodb" || settings["systemLog.path"] != "/var/log/mongod.log" || !reflect.DeepEqual(paths.data, []string{"/srv/mongodb"}) || !reflect.DeepEqual(paths.logs, []string{"/var/log/mongod.log"}) {
		t.Fatalf("lost observations or read error: settings=%v paths=%+v err=%v", settings, paths, err)
	}
}
