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
	"github.com/debugc-clis/diskc/internal/textfmt"
)

func TestClickHouseConfigLiteralScalarsAndRoles(t *testing.T) {
	for _, root := range []string{"clickhouse", "yandex"} {
		t.Run(root, func(t *testing.T) {
			content := `<?xml version="1.0"?>
<!-- <path>/commented</path> -->
<` + root + `>
  <path>
    /srv/clickhouse#blue &amp; space
  </path><tcp_port>9000</tcp_port>
  <logger><log><![CDATA[./logs/#blue]]><!-- split --> &amp; space.log</log>
    <errorlog>/logs/error&#35;blue.log</errorlog><size>100M</size><count>3</count><level>trace</level>
  </logger>
  <tmp_path>/tmp/clickhouse</tmp_path>
  <storage_configuration><disks><local><path>/nested-disk</path></local></disks></storage_configuration>
  <distributed_ddl><path>/zookeeper/node</path></distributed_ddl>
  <user_directories><users_xml><path>/etc/users.xml</path></users_xml></user_directories>
  <other><logger><log>/unrelated.log</log></logger><path>/other</path></other>
  <log>/top-level.log</log><dir>/wrong</dir><replication_password>secret</replication_password>
</` + root + `>`
			settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/clickhouse-server/config.xml", "clickhouse")
			wantSettings := map[string]string{
				"path": "/srv/clickhouse#blue & space", "tcp_port": "9000", "tmp_path": "/tmp/clickhouse",
				"logger.log": "./logs/#blue & space.log", "logger.errorlog": "/logs/error#blue.log",
				"logger.size": "100M", "logger.count": "3", "logger.level": "trace",
			}
			if err != nil || !reflect.DeepEqual(settings, wantSettings) || !reflect.DeepEqual(paths.data, []string{"/srv/clickhouse#blue & space"}) || !reflect.DeepEqual(paths.logs, []string{"/etc/clickhouse-server/logs/#blue & space.log", "/logs/error#blue.log"}) {
				t.Fatalf("wrong XML observations: settings=%q paths=%+v err=%v", settings, paths, err)
			}
		})
	}
	settings, paths, err := parseConfigReader(strings.NewReader("\ufeff<?xml version=\"1.0\"?><clickhouse><path>/srv/with\ufeffmarker</path></clickhouse>"), "/etc/clickhouse-server/config.xml", "clickhouse")
	if err != nil || settings["path"] != "/srv/with\ufeffmarker" || !reflect.DeepEqual(paths.data, []string{"/srv/with\ufeffmarker"}) {
		t.Fatalf("UTF-8 encoding marker or literal scalar marker mishandled: settings=%q paths=%+v err=%v", settings, paths, err)
	}
}

func TestClickHouseConfigUnresolvedAndEmptyScalars(t *testing.T) {
	for _, content := range []string{
		`<clickhouse><path/><path>   </path><logger><log/><errorlog>filename.log</errorlog></logger></clickhouse>`,
		`<clickhouse><path><nested>/wrong</nested></path><logger><log>/wrong<include/>.log</log></logger></clickhouse>`,
		`<clickhouse><path>/wrong<?include unresolved?></path><logger><log><?include unresolved?>/wrong</log></logger></clickhouse>`,
		`<clickhouse><path from_env="DATA">/wrong</path><path remove="remove">/wrong</path><path replace="replace">/wrong</path><path incl="data">/wrong</path><path from_zk="/node">/wrong</path></clickhouse>`,
		`<clickhouse><logger from_env="LOGGER"><log>/wrong</log></logger><other from_zk="/node"><path>/wrong</path></other></clickhouse>`,
		`<clickhouse replace="replace"><path>/wrong</path><logger><log>/wrong</log></logger></clickhouse>`,
		`<clickhouse xmlns="urn:example"><path>/wrong</path></clickhouse>`,
		`<p:clickhouse xmlns:p="urn:example"><p:path>/wrong</p:path></p:clickhouse>`,
		`<clickhouse><p:path>/wrong</p:path><logger><p:log>/wrong</p:log></logger></clickhouse>`,
		`<clickhouse><Path>/wrong</Path><LOGGER><log>/wrong</log></LOGGER></clickhouse>`,
	} {
		t.Run(content, func(t *testing.T) {
			_, paths, err := parseConfigReader(strings.NewReader(content), "/etc/clickhouse-server/config.xml", "clickhouse")
			if err != nil || len(paths.data) != 0 || len(paths.logs) != 0 {
				t.Fatalf("unresolved/empty XML invented paths: paths=%+v err=%v", paths, err)
			}
		})
	}
}

func TestClickHouseConfigPathsReachRun(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data#blue & space")
	log := filepath.Join(root, "log#blue & space")
	for _, path := range []string{data, log, filepath.Join(root, "data"), filepath.Join(root, "nested"), filepath.Join(root, "log"), filepath.Join(root, "substitution")} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(root, "config.xml")
	content := `<clickhouse><path>data#blue &amp; space</path>
<path from_env="DATA">substitution</path>
<logger><log>./log#blue &amp; space</log><level>line&#10;&#9;#blue</level></logger>
<storage_configuration><disks><local><path>nested</path></local></disks></storage_configuration>
</clickhouse>`
	if err := os.WriteFile(config, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	defs := []definition{{Engine: "clickhouse", ConfigGlobs: []string{config}}}
	getInstances := func() []Instance { return discoverInstances(defs, nil, parseConfig) }
	instances := getInstances()
	if len(instances) != 1 || !reflect.DeepEqual(instances[0].DataPaths, []string{data}) || !reflect.DeepEqual(instances[0].LogPaths, []string{log}) {
		t.Fatalf("incorrect XML discovery despite existing wrong targets: %+v", instances)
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
			t.Fatalf("capacity measured for non-data XML lead: %q", path)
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
	for _, want := range []string{"Database: clickhouse", "Data paths\n  " + data, "Log paths\n  " + log, "Filesystem: " + data, "logger.level", textfmt.Safe("line\n\t#blue")} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing %q: %s", want, output.String())
		}
	}
	if strings.Contains(output.String(), "Filesystem: "+log) || strings.Contains(output.String(), "line\n\t#blue") {
		t.Fatalf("unsafe/log-scan XML text: %q", output.String())
	}
	output.Reset()
	if err := Run([]string{"--sample", "0", "--json"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	var decoded []Instance
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || !reflect.DeepEqual(decoded[0].DataPaths, []string{data}) || !reflect.DeepEqual(decoded[0].LogPaths, []string{log}) || !reflect.DeepEqual(decoded[0].Settings, instances[0].Settings) || decoded[0].Settings["logger.level"] != "line\n\t#blue" || len(decoded[0].Filesystems) != 1 || decoded[0].Filesystems[0].Path != data || !reflect.DeepEqual(scanned, []string{data, data}) {
		t.Fatalf("wrong XML JSON/scan fidelity: %s; scans=%q", output.String(), scanned)
	}
}

func TestClickHouseConfigFailuresKeepCompletedPrefix(t *testing.T) {
	prefix := `<clickhouse><path>/srv/clickhouse#blue</path><logger><log>/logs/clickhouse#blue</log></logger><tcp_port>9000</tcp_port>`
	for _, test := range []struct {
		name   string
		reader io.Reader
		want   string
		isErr  error
	}{
		{"io", io.MultiReader(strings.NewReader(prefix), failedConfigReader{syscall.EIO}), "input/output error", syscall.EIO},
		{"unclosed", strings.NewReader(prefix + `<path>/unfinished`), "unexpected EOF", nil},
		{"mismatched", strings.NewReader(prefix + `<path>/unfinished</wrong>`), "closed by", nil},
		{"invalid_entity", strings.NewReader(prefix + `<path>/wrong&undefined;</path></clickhouse>`), "entity", nil},
		{"nul", strings.NewReader(prefix + "<path>/wrong\x00</path></clickhouse>"), "illegal character", nil},
		{"depth", strings.NewReader(prefix + strings.Repeat("<nested>", clickHouseMaxDepth)), "depth exceeds", nil},
		{"scalar", strings.NewReader(prefix + `<path>` + strings.Repeat("x", clickHouseMaxScalarBytes+1) + `</path></clickhouse>`), "scalar path exceeds", nil},
		{"fragmented_scalar", strings.NewReader(prefix + `<path>` + strings.Repeat("x", clickHouseMaxScalarBytes/2) + `<![CDATA[` + strings.Repeat("x", clickHouseMaxScalarBytes/2+1) + `]]></path></clickhouse>`), "scalar path exceeds", nil},
		{"huge_comment", strings.NewReader(prefix + `<!--` + strings.Repeat("x", clickHouseMaxTokenBytes) + `--></clickhouse>`), "token exceeds", nil},
		{"huge_attribute", strings.NewReader(prefix + `<path from_env="` + strings.Repeat("x", clickHouseMaxTokenBytes) + `">/wrong</path></clickhouse>`), "token exceeds", nil},
		{"huge_ignored_text", strings.NewReader(prefix + `<irrelevant>` + strings.Repeat("x", clickHouseMaxTokenBytes) + `</irrelevant></clickhouse>`), "token exceeds", nil},
		{"multiple_roots", strings.NewReader(prefix + `</clickhouse><clickhouse><path>/wrong</path></clickhouse>`), "multiple root", nil},
		{"trailing_text", strings.NewReader(prefix + `</clickhouse>/wrong`), "text outside", nil},
		{"trailing_bom", strings.NewReader(prefix + "</clickhouse>\ufeff"), "text outside", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings, paths, err := parseConfigReader(test.reader, "/etc/clickhouse-server/config.xml", "clickhouse")
			if err == nil || !strings.Contains(err.Error(), test.want) || test.isErr != nil && !errors.Is(err, test.isErr) || settings["path"] != "/srv/clickhouse#blue" || settings["tcp_port"] != "9000" || !reflect.DeepEqual(paths.data, []string{"/srv/clickhouse#blue"}) || !reflect.DeepEqual(paths.logs, []string{"/logs/clickhouse#blue"}) {
				t.Fatalf("lost XML prefix/error or invented unfinished path: settings=%q paths=%+v err=%v", settings, paths, err)
			}
		})
	}
	for _, content := range []string{"", "plain text", " \ufeff<clickhouse><path>/wrong</path></clickhouse>", `<other><path>/wrong</path></other>`, `<CLICKHOUSE><path>/wrong</path></CLICKHOUSE>`} {
		settings, paths, err := parseConfigReader(strings.NewReader(content), "/etc/clickhouse-server/config.xml", "clickhouse")
		if err == nil || len(settings) != 0 || len(paths.data) != 0 || len(paths.logs) != 0 {
			t.Fatalf("invalid document invented observations: %q settings=%q paths=%+v err=%v", content, settings, paths, err)
		}
	}
}

func TestClickHouseXMLFailureWarningReachesRun(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config\n\t.xml")
	if err := os.WriteFile(config, []byte(`<clickhouse><tcp_port>9000</tcp_port><path>/unfinished`), 0o644); err != nil {
		t.Fatal(err)
	}
	getInstances := func() []Instance {
		return discoverInstances([]definition{{Engine: "clickhouse", ConfigGlobs: []string{config}}}, nil, parseConfig)
	}
	instances := getInstances()
	if len(instances) != 1 || instances[0].Settings["tcp_port"] != "9000" || len(instances[0].DataPaths) != 0 || len(instances[0].Warnings) != 1 {
		t.Fatalf("XML failure lost prefix/warning or invented data: %+v", instances)
	}
	warning := instances[0].Warnings[0]
	for _, want := range []string{config, "unexpected EOF", "discovery may be incomplete", "verify the configuration and access", "affected service user"} {
		if !strings.Contains(warning, want) {
			t.Fatalf("missing XML failure evidence %q in %q", want, warning)
		}
	}
	oldDiscover := discover
	t.Cleanup(func() { discover = oldDiscover })
	discover = getInstances
	var output, stderr bytes.Buffer
	if err := Run([]string{"--sample", "0"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), textfmt.Safe(warning)) || strings.Contains(output.String(), config) {
		t.Fatalf("XML warning text not escaped: %q", output.String())
	}
	output.Reset()
	if err := Run([]string{"--sample", "0", "--json"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	var decoded []Instance
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || !reflect.DeepEqual(decoded[0].Warnings, []string{warning}) || len(decoded[0].Filesystems) != 0 || decoded[0].Settings["tcp_port"] != "9000" {
		t.Fatalf("XML warning/prefix JSON fidelity lost: %s", output.String())
	}
}
