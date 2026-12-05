package database

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/debugc-clis/diskc/internal/disk"
)

func TestClickHouseTruncatedProcessRequiresExecutable(t *testing.T) {
	names := map[string]string{
		"2": "clickhouse-serv", "10": "clickhouse-serv", "11": "clickhouse-serv", "12": "clickhouse-serv",
		"20": "clickhouse", "21": "clickhouse-client", "22": "clickhouse-serve", "23": "clickhouse-serv-extra",
		"30": "clickhouse-serv", "31": "clickhouse-serv", "32": "clickhouse-serv", "33": "clickhouse-serv",
		"34": "clickhouse-serv", "35": "clickhouse-serv", "36": "clickhouse-serv", "37": "clickhouse-serv",
		"40": "clickhouse-server", "41": "postgres",
	}
	root := processFixture(t, names)
	targets := map[string]string{
		"2": "/usr/bin/clickhouse", "10": "/opt/clickhouse-server", "11": "/usr/bin/clickhouse (deleted)", "12": "/opt/clickhouse-server (deleted)",
		"30": "/usr/bin/clickhouse-client", "31": "/usr/bin/clickhouse-extra", "32": "/usr/bin/my-clickhouse", "33": "/opt/clickhouse/server",
		"34": "", "35": "/usr/bin/clickhouse (deleted) (deleted)", "36": "/usr/bin/clickhouse-server-extra", "37": "/usr/bin/clickhouse\n",
		"40": "/usr/bin/custom-server", "41": "/usr/bin/postgres",
	}
	processes, warnings := processTableForOS("linux", root, os.ReadDir, os.ReadFile, func(path string) (string, error) {
		pid := filepath.Base(filepath.Dir(path))
		target, ok := targets[pid]
		if !ok {
			t.Fatalf("unrecognized comm %q must not probe exe", names[pid])
		}
		return target, nil
	})
	want := map[string][]Process{
		"clickhouse": {
			{PID: 2, Process: "clickhouse-serv", Exe: targets["2"]},
			{PID: 10, Process: "clickhouse-serv", Exe: targets["10"]},
			{PID: 11, Process: "clickhouse-serv", Exe: targets["11"]},
			{PID: 12, Process: "clickhouse-serv", Exe: targets["12"]},
			{PID: 40, Process: "clickhouse-server", Exe: targets["40"]},
		},
		"postgresql": {{PID: 41, Process: "postgres", Exe: targets["41"]}},
	}
	if !reflect.DeepEqual(processes, want) || len(warnings) != 0 {
		t.Fatalf("incorrect executable corroboration or PID order: processes=%+v warnings=%v", processes, warnings)
	}
}

func TestClickHouseTruncatedProcessLinkFailures(t *testing.T) {
	for _, reason := range []error{os.ErrPermission, syscall.EIO, os.ErrNotExist, syscall.ESRCH} {
		t.Run(reason.Error(), func(t *testing.T) {
			root := processFixture(t, map[string]string{"1": "clickhouse-serv", "2": "clickhouse-server", "3": "redis-server"})
			processes, warnings := processTableForOS("linux", root, os.ReadDir, os.ReadFile, func(path string) (string, error) {
				return "/usr/bin/clickhouse", &os.PathError{Op: "readlink", Path: path, Err: reason}
			})
			want := map[string][]Process{
				"clickhouse": {{PID: 2, Process: "clickhouse-server"}},
				"redis":      {{PID: 3, Process: "redis-server"}},
			}
			if !reflect.DeepEqual(processes, want) {
				t.Fatalf("unconfirmed target used or existing exact match lost: %+v", processes)
			}
			if reason == os.ErrNotExist || reason == syscall.ESRCH {
				if len(warnings) != 0 {
					t.Fatalf("process disappearance must be quiet: %v", warnings)
				}
				return
			}
			if len(warnings) != 1 {
				t.Fatalf("expected one aggregate visibility warning: %v", warnings)
			}
			for _, part := range []string{"discovery partial", "0 process names and 3 matched executable links", filepath.Join(root, "1", "exe"), reason.Error(), "verify process visibility"} {
				if !strings.Contains(warnings[0], part) {
					t.Fatalf("missing %q in %q", part, warnings[0])
				}
			}
		})
	}
}

func TestClickHouseTruncatedProcessRunEvidence(t *testing.T) {
	oldDiscover, oldUsage, oldScan, oldMeasure, oldAttribute := discover, filesystemUsage, scan, measureGrowthGroups, attributeWriters
	t.Cleanup(func() {
		discover, filesystemUsage, scan, measureGrowthGroups, attributeWriters = oldDiscover, oldUsage, oldScan, oldMeasure, oldAttribute
	})
	filesystemUsage = func(string) (disk.Filesystem, error) {
		t.Fatal("process evidence must not measure unknown paths")
		return disk.Filesystem{}, nil
	}
	scan = func(string, uint64, int, int) ([]disk.File, []disk.Directory, disk.ScanScope, []string, error) {
		t.Fatal("process evidence must not supply scan roots")
		return nil, nil, disk.ScanScope{}, nil, nil
	}
	measureGrowthGroups = func(groups [][]disk.File, filesystems []*disk.Filesystem, _ time.Duration) error {
		if len(groups) != 0 || len(filesystems) != 0 {
			t.Fatal("process evidence must not supply measurement groups")
		}
		return nil
	}
	attributeWriters = func(files []disk.File) []string {
		if len(files) != 0 {
			t.Fatal("process evidence must not attribute files")
		}
		return nil
	}
	root := processFixture(t, map[string]string{"2": "clickhouse-serv"})
	rawExe := "/opt/path\n\x1b[31m\r/clickhouse (deleted)"
	for _, failed := range []bool{false, true} {
		processes, warnings := processTableForOS("linux", root, os.ReadDir, os.ReadFile, func(string) (string, error) {
			if failed {
				return rawExe, os.ErrPermission
			}
			return rawExe, nil
		})
		instances := discoverInstancesWithProcessWarnings([]definition{{Engine: "clickhouse"}}, processes, warnings, parseConfig,
			func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }, func([]string) ([]string, []string) { return nil, nil })
		discover = func() []Instance { return instances }
		var output, stderr bytes.Buffer
		if err := Run([]string{"--sample", "0"}, &output, &stderr); err != nil {
			t.Fatal(err)
		}
		if failed {
			if !strings.Contains(output.String(), "Database candidate: clickhouse") || !strings.Contains(output.String(), "1 matched executable links") || strings.Contains(output.String(), "PID 2") {
				t.Fatalf("unconfirmed candidate reported as process: %q", output.String())
			}
		} else {
			for _, part := range []string{"Database: clickhouse", "PID 2  clickhouse-serv", `path\n\x1b[31m\r/clickhouse (deleted)`} {
				if !strings.Contains(output.String(), part) {
					t.Fatalf("missing observed evidence %q: %q", part, output.String())
				}
			}
		}
		if strings.ContainsAny(output.String(), "\x1b\r") || strings.Contains(output.String(), "Filesystem:") {
			t.Fatalf("unsafe or fabricated process report: %q", output.String())
		}
		output.Reset()
		if err := Run([]string{"--sample", "0", "--json"}, &output, &stderr); err != nil {
			t.Fatal(err)
		}
		var decoded []Instance
		if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded) != 1 || !reflect.DeepEqual(decoded[0].Processes, processes["clickhouse"]) || !reflect.DeepEqual(decoded[0].Warnings, warnings) || len(decoded[0].Filesystems) != 0 || stderr.Len() != 0 {
			t.Fatalf("lost JSON evidence: %s stderr=%q", output.String(), stderr.String())
		}
		if !failed && (decoded[0].Processes[0].Process != "clickhouse-serv" || decoded[0].Processes[0].Exe != rawExe) {
			t.Fatalf("JSON changed observations: %s", output.String())
		}
		for _, key := range []string{`"configs"`, `"data_paths"`, `"filesystems"`, `"usage"`, `"files"`, `"fastest_growing"`} {
			if strings.Contains(output.String(), key) {
				t.Fatalf("process evidence invented %s: %s", key, output.String())
			}
		}
	}
}
