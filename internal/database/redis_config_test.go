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

func TestRedisConfigScalarTokenRules(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{`/srv/redis#blue`, "/srv/redis#blue"},
		{`"/srv/redis#blue space"`, "/srv/redis#blue space"},
		{`'/srv/redis#blue space'`, "/srv/redis#blue space"},
		{`/srv/"redis#blue space"`, "/srv/redis#blue space"},
		{`'/srv/it\'s#blue'`, "/srv/it's#blue"},
		{`'/srv/back\\slash\n\x41'`, `/srv/back\\slash\n\x41`},
		{`"/srv/back\\slash\"quote\#blue"`, "/srv/back\\slash\"quote#blue"},
		{`"/srv/\x41\x4a\xFF\x1b"`, "/srv/AJ\xff\x1b"},
		{`"/srv/\n\r\t\b\a\f\141\xG1\x4"`, "/srv/\n\r\t\b\af141xG1x4"},
		{`/srv/back\slash`, `/srv/back\slash`},
		{`/srv/hash#`, "/srv/hash#"},
		{`"  /srv/space  "`, "  /srv/space  "},
		{"\v\f/srv/leading", "/srv/leading"},
		{"/srv/embedded\v\f", "/srv/embedded\v\f"},
		{"\"/srv/quoted\"\v\f", "/srv/quoted"},
		{"/srv/nonbreaking\u00a0space", "/srv/nonbreaking\u00a0space"},
	} {
		t.Run(test.input, func(t *testing.T) {
			settings, paths, err := parseConfigReader(strings.NewReader("DiR\t"+test.input+"\r\n"), "/etc/redis.conf", "redis")
			if err != nil || settings["dir"] != test.want || !reflect.DeepEqual(paths.data, []string{resolve("/etc", test.want)}) {
				t.Fatalf("wrong decoded setting/path: settings=%q paths=%q err=%v; want %q", settings, paths.data, err, test.want)
			}
		})
	}
	content := "  # ignored\nPORT 6379\nappendonly yes\nappendfilename \"append#blue.aof\"\nlogfile './logs/redis#blue log'\n"
	settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/redis.conf", "redis")
	if err != nil || settings["port"] != "6379" || settings["appendonly"] != "yes" || settings["appendfilename"] != "append#blue.aof" || !reflect.DeepEqual(paths.logs, []string{"/etc/logs/redis#blue log"}) || len(paths.data) != 0 {
		t.Fatalf("lost scalar observations or confused roles: settings=%q paths=%+v err=%v", settings, paths, err)
	}
}

func TestRedisConfigUnreliableLinesDoNotInventPaths(t *testing.T) {
	for _, input := range []string{
		`"/wrong`, `'/wrong`, `"/wrong"suffix`, `'/wrong'suffix`, `"/wrong"'/other'`,
		`/wrong extra`, `/wrong # comment`, `"/wrong" # comment`, `"/wrong"#comment`,
		`"/wrong\"`, `'/wrong\'`, `"/wrong\x00suffix"`, "/wrong\x00suffix", "", " ",
		`= /wrong`,
	} {
		t.Run(input, func(t *testing.T) {
			content := "dir " + input + "\nlogfile " + input + "\nport 6379\n"
			settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/redis.conf", "redis")
			if err != nil || len(settings) != 1 || settings["port"] != "6379" || len(paths.data) != 0 || len(paths.logs) != 0 {
				t.Fatalf("invented observations or lost later line: settings=%q paths=%+v err=%v", settings, paths, err)
			}
		})
	}
	content := "dir \"\"\nlogfile ''\npath /wrong\ndatadir /wrong\ndbpath /wrong\ndata_directory /wrong\nloglevel /wrong\nappenddirname /wrong\nDİR /wrong\n"
	settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/redis.conf", "redis")
	if err != nil || settings["dir"] != "" || settings["logfile"] != "" || len(settings) != 9 || len(paths.data) != 0 || len(paths.logs) != 0 {
		t.Fatalf("empty/other settings invented roots: settings=%q paths=%+v err=%v", settings, paths, err)
	}
}

func TestRedisConfigQuotedPathsReachRun(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data#blue's space")
	wrong := filepath.Join(root, "data")
	log := filepath.Join(root, "log#blue's space")
	for _, path := range []string{data, wrong, log, filepath.Join(root, "log")} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(root, "redis.conf")
	content := "dir \"data#blue's space\"\nlogfile \"./log#blue's space\"\nappendfilename \"line\\n\\x1b#blue\"\n"
	if err := os.WriteFile(config, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	defs := []definition{{Engine: "redis", ConfigGlobs: []string{config}}}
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
	for _, want := range []string{"Database: redis", "Data paths\n  " + data, "Log paths\n  " + log, "Filesystem: " + data, textfmt.Safe("line\n\x1b#blue")} {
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
	if len(decoded) != 1 || !reflect.DeepEqual(decoded[0].DataPaths, []string{data}) || !reflect.DeepEqual(decoded[0].LogPaths, []string{log}) || !reflect.DeepEqual(decoded[0].Settings, instances[0].Settings) || decoded[0].Settings["appendfilename"] != "line\n\x1b#blue" || len(decoded[0].Filesystems) != 1 || decoded[0].Filesystems[0].Path != data {
		t.Fatalf("lost JSON path/setting fidelity: %s", output.String())
	}
	if !reflect.DeepEqual(scanned, []string{data, data}) {
		t.Fatalf("wrong scan roots: %q", scanned)
	}
}

func TestRedisConfigReadFailuresKeepQuotedPrefix(t *testing.T) {
	prefix := "dir \"/srv/redis#blue\"\nlogfile '/logs/redis#blue'\nport 6379\n"
	for _, test := range []struct {
		name   string
		reader io.Reader
		want   error
	}{
		{"io", io.MultiReader(strings.NewReader(prefix), failedConfigReader{syscall.EIO}), syscall.EIO},
		{"long_line", strings.NewReader(prefix + strings.Repeat("x", bufio.MaxScanTokenSize)), bufio.ErrTooLong},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings, paths, err := parseConfigReader(test.reader, "/etc/redis.conf", "redis")
			if !errors.Is(err, test.want) || settings["port"] != "6379" || settings["dir"] != "/srv/redis#blue" || !reflect.DeepEqual(paths.data, []string{"/srv/redis#blue"}) || !reflect.DeepEqual(paths.logs, []string{"/logs/redis#blue"}) {
				t.Fatalf("lost prefix/error: settings=%q paths=%+v err=%v", settings, paths, err)
			}
		})
	}
}
