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

func processFixture(t *testing.T, names map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for pid, name := range names {
		dir := filepath.Join(root, pid)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/usr/bin/"+name, filepath.Join(dir, "exe")); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestDatabaseProcessDiscoveryUnavailableAndNonLinux(t *testing.T) {
	for _, reason := range []error{os.ErrNotExist, os.ErrPermission, syscall.EIO} {
		t.Run(reason.Error(), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "proc\n\x1b[31m\r")
			processes, warnings := processTableForOS("linux", root, func(path string) ([]os.DirEntry, error) {
				return nil, &os.PathError{Op: "readdir", Path: path, Err: reason}
			}, func(string) ([]byte, error) { t.Fatal("root failure must not read names"); return nil, nil }, func(string) (string, error) { t.Fatal("root failure must not read links"); return "", nil })
			if len(processes) != 0 || len(warnings) != 1 {
				t.Fatalf("missing unavailable observation: processes=%v warnings=%v", processes, warnings)
			}
			for _, part := range []string{"Linux database process discovery unavailable", root, reason.Error(), "an empty processes result does not establish", "affected service user", "verify process visibility"} {
				if !strings.Contains(warnings[0], part) {
					t.Fatalf("missing %q in %q", part, warnings[0])
				}
			}
		})
	}
	for _, goos := range []string{"darwin", "freebsd", "windows"} {
		processes, warnings := processTableForOS(goos, "/proc", func(string) ([]os.DirEntry, error) { t.Fatal("non-Linux must skip /proc"); return nil, nil }, func(string) ([]byte, error) { t.Fatal("non-Linux must skip names"); return nil, nil }, func(string) (string, error) { t.Fatal("non-Linux must skip links"); return "", nil })
		if len(processes) != 0 || len(warnings) != 0 {
			t.Fatalf("unexpected %s process evidence: %v %v", goos, processes, warnings)
		}
	}
}

func TestDatabaseProcessDiscoveryPartialKeepsMatches(t *testing.T) {
	root := processFixture(t, map[string]string{"11": "redis-server", "12": "mysqld", "13": "postgres", "14": "mongod", "20": "redis-server", "21": "redis-server", "22": "mongod", "23": "mysqld", "24": "postgres", "25": "unrelated", "2": "redis-server", "nonnumeric": "redis-server", "0": "redis-server", "-1": "redis-server"})
	if err := os.WriteFile(filepath.Join(root, "26"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	names := map[string]error{"11": os.ErrPermission, "12": syscall.EIO, "13": os.ErrNotExist, "14": syscall.ESRCH}
	links := map[string]error{"21": os.ErrPermission, "22": syscall.EIO, "23": os.ErrNotExist, "24": syscall.ESRCH}
	processes, warnings := processTableForOS("linux", root, func(path string) ([]os.DirEntry, error) {
		entries, err := os.ReadDir(path)
		if err != nil {
			t.Fatal(err)
		}
		return entries, syscall.EIO
	}, func(path string) ([]byte, error) {
		if err := names[filepath.Base(filepath.Dir(path))]; err != nil {
			return nil, err
		}
		return os.ReadFile(path)
	}, func(path string) (string, error) {
		pid := filepath.Base(filepath.Dir(path))
		if pid == "25" {
			t.Fatal("unmatched names must not probe executable links")
		}
		if err := links[pid]; err != nil {
			return "unconfirmed partial target", err
		}
		return os.Readlink(path)
	})
	want := map[string][]Process{
		"redis":   {{PID: 2, Process: "redis-server", Exe: "/usr/bin/redis-server"}, {PID: 20, Process: "redis-server", Exe: "/usr/bin/redis-server"}, {PID: 21, Process: "redis-server"}},
		"mongodb": {{PID: 22, Process: "mongod"}}, "mysql": {{PID: 23, Process: "mysqld"}}, "postgresql": {{PID: 24, Process: "postgres"}},
	}
	if !reflect.DeepEqual(processes, want) || len(warnings) != 2 {
		t.Fatalf("lost partial matches: processes=%+v warnings=%v", processes, warnings)
	}
	for index, parts := range [][]string{{"discovery partial", root, syscall.EIO.Error()}, {"discovery partial", "2 process names and 2 matched executable links", filepath.Join(root, "11", "comm"), os.ErrPermission.Error(), "verify process visibility"}} {
		for _, part := range parts {
			if !strings.Contains(warnings[index], part) {
				t.Fatalf("missing %q in %q", part, warnings[index])
			}
		}
	}
}

func TestDatabaseProcessDiscoveryTransientExitsAreQuiet(t *testing.T) {
	root := processFixture(t, map[string]string{"1": "postgres", "2": "mysqld", "3": "redis-server", "4": "mongod"})
	processes, warnings := processTableForOS("linux", root, os.ReadDir, func(path string) ([]byte, error) {
		switch filepath.Base(filepath.Dir(path)) {
		case "1":
			return nil, &os.PathError{Op: "read", Path: path, Err: os.ErrNotExist}
		case "2":
			return nil, &os.PathError{Op: "read", Path: path, Err: syscall.ESRCH}
		}
		return os.ReadFile(path)
	}, func(path string) (string, error) {
		if filepath.Base(filepath.Dir(path)) == "3" {
			return "", &os.PathError{Op: "readlink", Path: path, Err: os.ErrNotExist}
		}
		return "", &os.PathError{Op: "readlink", Path: path, Err: syscall.ESRCH}
	})
	if len(warnings) != 0 || len(processes) != 2 || len(processes["redis"]) != 1 || len(processes["mongodb"]) != 1 || processes["redis"][0].Exe != "" {
		t.Fatalf("normal process exits warned or discarded matches: processes=%v warnings=%v", processes, warnings)
	}
	processes, warnings = processTableForOS("linux", t.TempDir(), os.ReadDir, os.ReadFile, os.Readlink)
	if len(processes) != 0 || len(warnings) != 0 {
		t.Fatalf("successful empty observation warned: %v %v", processes, warnings)
	}
}

func TestDatabaseProcessWarningsKeepDiscoveryAndSlicesIndependent(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "redis.conf")
	if err := os.WriteFile(config, []byte("dir '"+root+"'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	processWarnings := make([]string, 1, 8)
	processWarnings[0] = "process discovery partial"
	sharedWarnings := make([]string, 1, 8)
	sharedWarnings[0] = "configuration search partial"
	processes := map[string][]Process{"redis": {{PID: 42, Process: "redis-server"}}}
	instances := discoverInstancesWithProcessWarnings([]definition{{Engine: "redis", ConfigGlobs: []string{config}}, {Engine: "mysql"}}, processes, processWarnings, parseConfig, os.Stat, func(patterns []string) ([]string, []string) {
		return patterns, sharedWarnings
	})
	if len(instances) != 2 || !reflect.DeepEqual(instances[0].Configs, []string{config}) || !reflect.DeepEqual(instances[0].DataPaths, []string{root}) || !reflect.DeepEqual(instances[0].Processes, processes["redis"]) || len(instances[1].Processes) != 0 || len(instances[1].DataPaths) != 0 {
		t.Fatalf("process warning disrupted discovery: %+v", instances)
	}
	wantWarnings := []string{"process discovery partial", "configuration search partial"}
	for _, instance := range instances {
		if !reflect.DeepEqual(instance.Warnings, wantWarnings) {
			t.Fatalf("lost warnings: %+v", instances)
		}
	}
	instances[0].Warnings[0] = "changed first engine"
	instances[0].Warnings[1] = "changed first search"
	if !reflect.DeepEqual(instances[1].Warnings, wantWarnings) || processWarnings[0] != wantWarnings[0] || sharedWarnings[0] != wantWarnings[1] {
		t.Fatalf("cross-engine warning alias: instances=%+v process=%v search=%v", instances, processWarnings, sharedWarnings)
	}
}

func TestDatabaseProcessDiscoveryWarningsRunTextAndJSON(t *testing.T) {
	root := filepath.Join(t.TempDir(), "proc\n\x1b[31m\r")
	processes, warnings := processTableForOS("linux", root, func(string) ([]os.DirEntry, error) { return nil, os.ErrPermission }, os.ReadFile, os.Readlink)
	instances := discoverInstancesWithProcessWarnings(definitions, processes, warnings, func(string, string) (map[string]string, parsedPaths, error) {
		t.Fatal("no configs may be parsed")
		return nil, parsedPaths{}, nil
	}, func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }, func([]string) ([]string, []string) { return nil, nil })
	oldDiscover, oldUsage, oldScan, oldMeasure, oldAttribute := discover, filesystemUsage, scan, measureGrowthGroups, attributeWriters
	t.Cleanup(func() {
		discover, filesystemUsage, scan, measureGrowthGroups, attributeWriters = oldDiscover, oldUsage, oldScan, oldMeasure, oldAttribute
	})
	discover = func() []Instance { return instances }
	filesystemUsage = func(string) (disk.Filesystem, error) {
		t.Fatal("warning must not measure unknown paths")
		return disk.Filesystem{}, nil
	}
	scan = func(string, uint64, int, int) ([]disk.File, []disk.Directory, disk.ScanScope, []string, error) {
		t.Fatal("warning must not scan unknown paths")
		return nil, nil, disk.ScanScope{}, nil, nil
	}
	measureGrowthGroups = func(groups [][]disk.File, filesystems []*disk.Filesystem, _ time.Duration) error {
		if len(groups) != 0 || len(filesystems) != 0 {
			t.Fatal("warning-only candidates must not supply measurement groups")
		}
		return nil
	}
	attributeWriters = func(files []disk.File) []string {
		if len(files) != 0 {
			t.Fatal("warning-only candidates must not attribute writers")
		}
		return nil
	}
	var output, stderr bytes.Buffer
	if err := Run([]string{"--sample", "0"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	if len(instances) != len(definitions) || strings.Count(output.String(), "Database candidate:") != len(definitions) || !strings.Contains(output.String(), `proc\n\x1b[31m\r`) || strings.ContainsAny(output.String(), "\x1b\r") || strings.Contains(output.String(), "No supported database") || strings.Contains(output.String(), "Filesystem:") {
		t.Fatalf("misleading or unsafe warning-only text: %q", output.String())
	}
	output.Reset()
	if err := Run([]string{"--sample", "0", "--json"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	var decoded []Instance
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != len(definitions) {
		t.Fatalf("lost warning-only engines: %s", output.String())
	}
	for _, instance := range decoded {
		if !reflect.DeepEqual(instance.Warnings, warnings) || len(instance.Processes) != 0 || len(instance.Filesystems) != 0 {
			t.Fatalf("JSON warning fidelity lost: %+v", instance)
		}
	}
	for _, forbidden := range []string{`"processes"`, `"configs"`, `"data_paths"`, `"filesystems"`, `"usage"`, `"files"`, `"fastest_growing"`} {
		if strings.Contains(output.String(), forbidden) {
			t.Fatalf("warning invented evidence %s: %s", forbidden, output.String())
		}
	}
	// A process name remains confirmed even when its executable link cannot
	// be read. Other visible executable labels retain text escaping and raw
	// JSON fidelity, and process-only evidence still supplies no scan roots.
	procRoot := processFixture(t, map[string]string{"31": "redis-server", "32": "redis-server"})
	rawExe := "/usr/bin/redis\n\x1b[31m\r"
	processes, warnings = processTableForOS("linux", procRoot, os.ReadDir, os.ReadFile, func(path string) (string, error) {
		if filepath.Base(filepath.Dir(path)) == "31" {
			return "", os.ErrPermission
		}
		return rawExe, nil
	})
	instances = discoverInstancesWithProcessWarnings([]definition{{Engine: "redis"}}, processes, warnings, parseConfig, os.Stat, func([]string) ([]string, []string) { return nil, nil })
	output.Reset()
	if err := Run([]string{"--sample", "0"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"Database: redis", "PID 31  redis-server", "PID 32  redis-server", "0 process names and 1 matched executable links", `redis\n\x1b[31m\r`} {
		if !strings.Contains(output.String(), part) {
			t.Fatalf("lost confirmed-process evidence %q: %q", part, output.String())
		}
	}
	if strings.ContainsAny(output.String(), "\x1b\r") || strings.Contains(output.String(), "Database candidate:") || strings.Contains(output.String(), "Filesystem:") {
		t.Fatalf("unsafe or misleading process-only text: %q", output.String())
	}
	output.Reset()
	if err := Run([]string{"--sample", "0", "--json"}, &output, &stderr); err != nil {
		t.Fatal(err)
	}
	decoded = nil
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || !reflect.DeepEqual(decoded[0].Processes, processes["redis"]) || !reflect.DeepEqual(decoded[0].Warnings, warnings) || len(decoded[0].Filesystems) != 0 || decoded[0].Processes[0].Exe != "" || decoded[0].Processes[1].Exe != rawExe || stderr.Len() != 0 {
		t.Fatalf("lost process-only JSON evidence: %s stderr=%s", output.String(), stderr.String())
	}
}
