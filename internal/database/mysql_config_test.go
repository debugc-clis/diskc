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

func TestMySQLConfigScalarRules(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{`"/srv/mysql#blue space" # tail`, "/srv/mysql#blue space"},
		{`'/srv/mysql#blue space'#tail`, "/srv/mysql#blue space"},
		{`/srv/mysql#comment`, "/srv/mysql"},
		{`/srv/mysql data #tail`, "/srv/mysql data"},
		{`"  /srv/mysql space  "`, "  /srv/mysql space  "},
		{`'/srv/it\'s#blue'`, "/srv/it's#blue"},
		{`"/srv/back\\slash\"quote\'single"`, "/srv/back\\slash\"quote'single"},
		{`"/srv/\n\t\r\b\s\x41\141\0"`, "/srv/\n\t\r\b \\x41\\141\\0"},
		{`/srv/one\stwo`, "/srv/one two"},
		{`/srv/back\#comment`, "/srv/back\\"},
		{`/srv/semi;literal`, "/srv/semi;literal"},
		{`"/srv/semi;literal"`, "/srv/semi;literal"},
		{`"/srv/it's#blue"`, "/srv/it's#blue"},
		{"/srv/nonbreaking\u00a0space", "/srv/nonbreaking\u00a0space"},
	} {
		t.Run(test.input, func(t *testing.T) {
			settings, paths, err := parseConfigReader(strings.NewReader("[mysqld]\ndatadir = "+test.input+"\n"), "/etc/my.cnf", "mysql")
			if err != nil || settings["datadir"] != test.want || !reflect.DeepEqual(paths.data, []string{resolve("/etc", test.want)}) {
				t.Fatalf("wrong scalar: settings=%q paths=%+v err=%v; want %q", settings, paths, err, test.want)
			}
		})
	}
	content := "[mysqld]\nlog-error='./log#blue space' # tail\ngeneral_log_file=./general\nslow-query-log-file=./slow\nlog-bin=./bin\nlog_bin_index=./bin.index\nrelay-log=./relay\nrelay_log_index=./relay.index\nport=3306\n"
	settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/my.cnf", "mysql")
	if err != nil || settings["port"] != "3306" || settings["log_error"] != "./log#blue space" || len(paths.data) != 0 || !reflect.DeepEqual(paths.logs, []string{"/etc/log#blue space", "/etc/general", "/etc/slow", "/etc/bin", "/etc/bin.index", "/etc/relay", "/etc/relay.index"}) {
		t.Fatalf("wrong log roles/settings: settings=%q paths=%+v err=%v", settings, paths, err)
	}
}

func TestMySQLConfigScopesAndUnreliableLines(t *testing.T) {
	for _, group := range []string{"mysqld", "server", "mariadb", "mariadbd", "client-server", "MySQLD", "SERVER", "mysqld \t"} {
		settings, paths, err := parseConfigReader(strings.NewReader("["+group+"] # server\ndatadir=/right\n"), "/etc/my.cnf", "mysql")
		if err != nil || settings["datadir"] != "/right" || !reflect.DeepEqual(paths.data, []string{"/right"}) {
			t.Fatalf("supported group %q lost: settings=%q paths=%+v err=%v", group, settings, paths, err)
		}
	}
	for _, header := range []string{"[client]", "[mysql]", "[mysqldump]", "[unknown]", "[mysqld-8.0]", "[mysqld_suffix]", "[ mysqld]", "[mysqld", "[]", "[mysqld] garbage", "[mysqld] ;not-supported", "[mysqld\x00]", "[mysqld]\x00"} {
		content := "datadir=/ungrouped\n[mysqld]\nport=3306\n" + header + "\ndatadir=/wrong\nlog_error=/wrong\n[mysqld]\ndatadir=/right\n"
		settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/my.cnf", "mysql")
		if err != nil || settings["datadir"] != "/right" || settings["port"] != "3306" || len(settings) != 2 || !reflect.DeepEqual(paths.data, []string{"/right"}) || len(paths.logs) != 0 {
			t.Fatalf("group boundary %q leaked: settings=%q paths=%+v err=%v", header, settings, paths, err)
		}
	}
	for _, value := range []string{`"/wrong`, `'/wrong`, `"/wrong"suffix`, `'/wrong'suffix`, `"/wrong" "other"`, `"/wrong\"`, "'/wrong\x00'", "/wrong\x00", `"/wrong";tail`} {
		content := "[mysqld]\ndatadir=" + value + "\nlog_error=" + value + "\nport=3306\n"
		settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/my.cnf", "mysql")
		if err != nil || len(settings) != 1 || settings["port"] != "3306" || len(paths.data) != 0 || len(paths.logs) != 0 {
			t.Fatalf("unreliable value %q invented paths: settings=%q paths=%+v err=%v", value, settings, paths, err)
		}
	}
	content := "[mysqld]\n; datadir=/wrong\n# datadir=/wrong\n!include /wrong\n!includedir /wrong\ndatadir=''\nlog_error=\nDATADIR=/wrong\ndata_directory=/wrong\ndbpath=/wrong\npath=/wrong\ndir=/wrong\nlog_output=/wrong\nlog_bin_basename=/wrong\nloose-datadir=/wrong\n"
	settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/my.cnf", "mysql")
	if err != nil || settings["datadir"] != "" || settings["log_error"] != "" || len(paths.data) != 0 || len(paths.logs) != 0 || settings["loose_datadir"] != "/wrong" {
		t.Fatalf("empty/other setting invented roots: settings=%q paths=%+v err=%v", settings, paths, err)
	}
}

func TestMySQLConfigQuotedPathsReachRun(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data#blue's space")
	wrong := filepath.Join(root, "data")
	log := filepath.Join(root, "log#blue's space")
	for _, path := range []string{data, wrong, log, filepath.Join(root, "log"), filepath.Join(root, "client")} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(root, "my.cnf")
	content := "[client]\ndatadir=client\n[mysqld]\ndatadir=\"data#blue's space\" # data\nlog-error=\"./log#blue's space\" # log lead only\nlog_output=\"line\\n\\t#blue\"\n"
	if err := os.WriteFile(config, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	defs := []definition{{Engine: "mysql", ConfigGlobs: []string{config}}}
	getInstances := func() []Instance { return discoverInstances(defs, nil, parseConfig) }
	instances := getInstances()
	if len(instances) != 1 || !reflect.DeepEqual(instances[0].DataPaths, []string{data}) || !reflect.DeepEqual(instances[0].LogPaths, []string{log}) {
		t.Fatalf("wrong discovery despite existing bad targets: %+v", instances)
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
			t.Fatalf("non-data capacity: %q", path)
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
	for _, want := range []string{"Database: mysql", "Data paths\n  " + data, "Log paths\n  " + log, "Filesystem: " + data, textfmt.Safe("line\n\t#blue")} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing %q: %s", want, output.String())
		}
	}
	if strings.Contains(output.String(), "Filesystem: "+log) || strings.Contains(output.String(), "line\n\t#blue") {
		t.Fatalf("unsafe/log scan text: %q", output.String())
	}
	output.Reset()
	if err := Run([]string{"--sample", "0", "--json"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	var decoded []Instance
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || !reflect.DeepEqual(decoded[0].DataPaths, []string{data}) || !reflect.DeepEqual(decoded[0].LogPaths, []string{log}) || !reflect.DeepEqual(decoded[0].Settings, instances[0].Settings) || decoded[0].Settings["log_output"] != "line\n\t#blue" || len(decoded[0].Filesystems) != 1 || decoded[0].Filesystems[0].Path != data || !reflect.DeepEqual(scanned, []string{data, data}) {
		t.Fatalf("wrong JSON/scan fidelity: %s; scans=%q", output.String(), scanned)
	}
}

func TestMySQLConfigReadFailuresKeepPrefix(t *testing.T) {
	prefix := "[mysqld]\ndatadir='/srv/mysql#blue'\nlog_error='/logs/mysql#blue'\nport=3306\n"
	for _, test := range []struct {
		name   string
		reader io.Reader
		want   error
	}{
		{"io", io.MultiReader(strings.NewReader(prefix), failedConfigReader{syscall.EIO}), syscall.EIO},
		{"long_line", strings.NewReader(prefix + strings.Repeat("x", bufio.MaxScanTokenSize)), bufio.ErrTooLong},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings, paths, err := parseConfigReader(test.reader, "/etc/my.cnf", "mysql")
			if !errors.Is(err, test.want) || settings["port"] != "3306" || settings["datadir"] != "/srv/mysql#blue" || !reflect.DeepEqual(paths.data, []string{"/srv/mysql#blue"}) || !reflect.DeepEqual(paths.logs, []string{"/logs/mysql#blue"}) {
				t.Fatalf("lost prefix/error: settings=%q paths=%+v err=%v", settings, paths, err)
			}
		})
	}
}
