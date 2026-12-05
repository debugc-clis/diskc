package database

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

const processDiscoveryConsequence = "an empty processes result does not establish that no supported database is running; run as the affected service user when practical and verify process visibility"

func processTable() (map[string][]Process, []string) {
	return processTableForOS(runtime.GOOS, "/proc", os.ReadDir, os.ReadFile, os.Readlink)
}

// Dependencies are local to an observation, so portable fixtures can exercise
// failures without changing the host's /proc or mutable package state.
func processTableForOS(goos, root string, readDir func(string) ([]os.DirEntry, error), readFile func(string) ([]byte, error), readlink func(string) (string, error)) (map[string][]Process, []string) {
	result := make(map[string][]Process)
	if goos != "linux" {
		return result, nil
	}
	entries, err := readDir(root)
	var warnings []string
	if err != nil {
		status := "unavailable"
		if len(entries) > 0 {
			status = "partial"
		}
		warnings = append(warnings, fmt.Sprintf("Linux database process discovery %s: cannot read %s: %v; %s", status, root, err, processDiscoveryConsequence))
	}
	names := map[string]string{
		"postgres": "postgresql", "postmaster": "postgresql",
		"mysqld": "mysql", "mariadbd": "mysql", "redis-server": "redis",
		"clickhouse-server": "clickhouse", "mongod": "mongodb",
	}
	var nameFailures, exeFailures int
	var firstFailure error
	recordFailure := func(counter *int, path string, err error) {
		// Processes routinely exit between the directory and metadata reads.
		if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
			return
		}
		(*counter)++
		if firstFailure == nil {
			firstFailure = fmt.Errorf("%s: %w", path, err)
		}
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || !entry.IsDir() {
			continue
		}
		commPath := filepath.Join(root, entry.Name(), "comm")
		data, err := readFile(commPath)
		if err != nil {
			recordFailure(&nameFailures, commPath, err)
			continue
		}
		name := strings.TrimSpace(string(data))
		engine, ok := names[name]
		// Linux comm normally contains at most 15 visible bytes. Do not
		// broaden this to generic clickhouse: that binary also runs clients
		// and other tools. The exact truncated server name needs executable
		// corroboration before it can supply a process observation.
		truncatedClickHouse := name == "clickhouse-serv"
		if !ok && !truncatedClickHouse {
			continue
		}
		exePath := filepath.Join(root, entry.Name(), "exe")
		exe, err := readlink(exePath)
		if err != nil {
			recordFailure(&exeFailures, exePath, err)
			if truncatedClickHouse {
				continue
			}
			exe = ""
		}
		if truncatedClickHouse {
			// A deleted executable's proc link has one kernel-added suffix.
			// Keep the original target in the report as observed evidence.
			base := filepath.Base(strings.TrimSuffix(exe, " (deleted)"))
			if base != "clickhouse" && base != "clickhouse-server" {
				continue
			}
			engine = "clickhouse"
		}
		result[engine] = append(result[engine], Process{PID: pid, Process: name, Exe: exe})
	}
	for engine := range result {
		sort.Slice(result[engine], func(i, j int) bool { return result[engine][i].PID < result[engine][j].PID })
	}
	if nameFailures+exeFailures > 0 {
		warnings = append(warnings, fmt.Sprintf("Linux database process discovery partial: could not read %d process names and %d matched executable links; first failure: %v; %s", nameFailures, exeFailures, firstFailure, processDiscoveryConsequence))
	}
	return result, warnings
}
