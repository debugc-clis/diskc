package report

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"syscall"
	"testing"

	"github.com/debugc-clis/diskc/internal/disk"
	"github.com/debugc-clis/diskc/internal/health"
)

func TestPrintJSON(t *testing.T) {
	var output bytes.Buffer
	data := Data{Filesystem: disk.Filesystem{Path: "/", FreeBytes: 1024, AvailableBytes: 1024}, Files: []disk.File{{Path: "/tmp/app.log", AllocatedBytes: 2048, ApparentBytes: 2048, Kind: "log"}}}
	if err := Print(&output, data, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"/tmp/app.log"`) || !strings.Contains(output.String(), `"allocated_bytes": 2048`) {
		t.Fatalf("unexpected JSON: %s", output.String())
	}
}

func TestPrintDistinguishesUnmeasuredGrowthFromMeasuredZero(t *testing.T) {
	for _, test := range []struct {
		status, note string
	}{
		{"measured", ""},
		{"replaced", "growth unmeasured: file replaced; resample"},
		{"unavailable", "growth unmeasured: file unavailable or no longer regular; last observed size"},
		{"", ""},
	} {
		t.Run(test.status, func(t *testing.T) {
			data := Data{Files: []disk.File{{Path: "/app.log", AllocatedBytes: 8192, Kind: "log", GrowthStatus: test.status}}}
			var output bytes.Buffer
			if err := Print(&output, data, false); err != nil {
				t.Fatal(err)
			}
			if test.note != "" && !strings.Contains(output.String(), test.note) {
				t.Fatalf("missing unmeasured-growth explanation: %s", output.String())
			}
			if test.note == "" && strings.Contains(output.String(), "growth unmeasured") {
				t.Fatalf("unexpected unavailable label: %s", output.String())
			}
			for _, forbidden := range []string{"↑", "↓", "Fastest growth", "rapid growth"} {
				if strings.Contains(output.String(), forbidden) {
					t.Fatalf("zero or unmeasured growth presented as a rate: %s", output.String())
				}
			}
			output.Reset()
			if err := Print(&output, data, true); err != nil {
				t.Fatal(err)
			}
			var decoded Data
			if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			if len(decoded.Files) != 1 || decoded.Files[0].GrowthStatus != test.status || decoded.Files[0].Growth != 0 {
				t.Fatalf("JSON lost sample status: %s", output.String())
			}
			if strings.Contains(output.String(), `"growth_status"`) != (test.status != "") {
				t.Fatalf("sampling-disabled status should be omitted: %s", output.String())
			}
		})
	}
}

func TestPrintIncludesGrowthAndDiagnostics(t *testing.T) {
	var output bytes.Buffer
	data := Data{
		Filesystem: disk.Filesystem{Path: "/", FreeBytes: 1024},
		Files:      []disk.File{{Path: "/large.log", AllocatedBytes: 2048, ApparentBytes: 2048, Kind: "log"}},
		Growing:    []disk.File{{Path: "/small-fast.log", AllocatedBytes: 10, ApparentBytes: 10, Kind: "log", Growth: 512}},
		Findings:   []health.Finding{{Severity: "warning", Kind: "device-io", Message: "sda: 99% busy"}},
	}
	if err := Print(&output, data, false); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{"Fastest growth", "/small-fast.log", "System diagnostics", "sda: 99% busy"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("expected %q in output: %s", expected, text)
		}
	}
}

func TestReadOnlyDiagnosticInTextAndJSON(t *testing.T) {
	for _, mode := range []string{"", "light"} {
		t.Run("mode="+mode, func(t *testing.T) {
			finding := health.Finding{Severity: "critical", Kind: "read-only-mount", Message: "/data\nblue is mounted read-only (ext4)"}
			data := Data{
				Mode:       mode,
				Filesystem: disk.Filesystem{Path: "/data\nblue", TotalBytes: 1000, AvailableBytes: 900, FreeBytes: 900, PressurePercent: 10},
				Findings:   []health.Finding{finding},
			}
			var output bytes.Buffer
			if err := Print(&output, data, false); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"Disk pressure: OK", "System diagnostics", `[critical] /data\nblue is mounted read-only (ext4)`} {
				if !strings.Contains(output.String(), want) {
					t.Fatalf("missing %q in text: %s", want, output.String())
				}
			}
			if strings.Contains(output.String(), finding.Message) {
				t.Fatalf("unescaped mount path in text: %q", output.String())
			}
			output.Reset()
			if err := Print(&output, data, true); err != nil {
				t.Fatal(err)
			}
			var decoded Data
			if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.Mode != mode || len(decoded.Findings) != 1 || decoded.Findings[0] != finding || decoded.Filesystem.AvailableBytes != 900 {
				t.Fatalf("diagnostic or capacity evidence lost in JSON: %s", output.String())
			}
			if !strings.Contains(output.String(), `"diagnostics"`) {
				t.Fatalf("missing diagnostics field: %s", output.String())
			}
		})
	}
}

func TestNetGrowthOutputAndJSON(t *testing.T) {
	data := Data{Filesystem: disk.Filesystem{Path: "/", AvailableBytes: 1000, GrowthBytesPerSecond: -100}, Growing: []disk.File{{Path: "/growing", Growth: 200}}}
	var output bytes.Buffer
	if err := Print(&output, data, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "Filesystem net growth:") || strings.Contains(output.String(), "Estimated full") || !strings.Contains(output.String(), "Fastest growth") {
		t.Fatalf("unexpected text: %s", output.String())
	}
	output.Reset()
	if err := Print(&output, data, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"growth_bytes_per_second": -100`) || strings.Contains(output.String(), `"full_in_seconds"`) || !strings.Contains(output.String(), `"fastest_growing"`) {
		t.Fatalf("unexpected JSON: %s", output.String())
	}
}

func TestPositiveNetGrowthShowsForecastBasis(t *testing.T) {
	data := Data{Filesystem: disk.Filesystem{Path: "/", AvailableBytes: 1000, GrowthBytesPerSecond: 100, GrowthBasis: "filesystem_available_bytes", FullInSeconds: 10}}
	var output bytes.Buffer
	if err := Print(&output, data, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Filesystem net growth:") || !strings.Contains(output.String(), "Estimated full at net growth:") {
		t.Fatalf("missing net growth label: %s", output.String())
	}
	output.Reset()
	if err := Print(&output, data, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"growth_basis": "filesystem_available_bytes"`) {
		t.Fatalf("missing JSON growth basis: %s", output.String())
	}
}

func TestPrintSummarizesWarningsAndShowsShrinkage(t *testing.T) {
	var output bytes.Buffer
	warnings := []string{"one", "two", "three", "four", "five", "six", "seven"}
	data := Data{
		Filesystem: disk.Filesystem{Path: "/", FreeBytes: 1024},
		Files:      []disk.File{{Path: "/shrinking.log", AllocatedBytes: 2048, ApparentBytes: 2048, Kind: "log", Growth: -512}},
		Warnings:   warnings,
	}
	if err := Print(&output, data, false); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{"↓ 512 B/s", "2 more warnings omitted", "Largest files"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("expected %q in output: %s", expected, text)
		}
	}
	if strings.Contains(text, "- six") || strings.Contains(text, "- seven") {
		t.Fatalf("expected warning details to be capped: %s", text)
	}
}

func TestPrintLabelsLightMode(t *testing.T) {
	var output bytes.Buffer
	data := Data{Mode: "light", Filesystem: disk.Filesystem{Path: "/", FreeBytes: 1024}}
	if err := Print(&output, data, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Light mode: process checks skipped") {
		t.Fatalf("expected light mode label: %s", output.String())
	}

	output.Reset()
	if err := Print(&output, data, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"mode": "light"`) {
		t.Fatalf("expected light mode in JSON: %s", output.String())
	}
}

func TestPrintEscapesTerminalControls(t *testing.T) {
	var output bytes.Buffer
	data := Data{
		Filesystem: disk.Filesystem{Path: "/safe\n\x1b[2J"},
		Files:      []disk.File{{Path: "/tmp/bad\tname", AllocatedBytes: 1, Kind: "log"}},
		Warnings:   []string{"warning\rnext"},
	}
	if err := Print(&output, data, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "\x1b") || !strings.Contains(output.String(), `\x1b`) || !strings.Contains(output.String(), `bad\tname`) {
		t.Fatalf("control characters were not escaped: %q", output.String())
	}
}

func TestPrintReturnsWriterError(t *testing.T) {
	err := Print(errorWriter{}, Data{Filesystem: disk.Filesystem{Path: "/"}}, false)
	if !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("expected EPIPE, got %v", err)
	}
}

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, syscall.EPIPE }

func TestPrintEmptyScanScopeInTextAndJSON(t *testing.T) {
	data := Data{ScanScope: &disk.ScanScope{Root: "/resolved/data", MaxDepth: 0, SkippedDepthDirectories: 1}}
	var output bytes.Buffer
	if err := Print(&output, data, false); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	if !strings.Contains(text, "Scan scope: /resolved/data | max directory depth 0 | 0 unique regular file(s) observed") || !strings.Contains(text, "depth=1") || strings.Index(text, "Scan scope:") > strings.Index(text, "No regular files") {
		t.Fatalf("empty scope not explained before results: %s", text)
	}
	output.Reset()
	if err := Print(&output, data, true); err != nil {
		t.Fatal(err)
	}
	var decoded Data
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ScanScope == nil || *decoded.ScanScope != *data.ScanScope {
		t.Fatalf("scope lost in JSON: %s", output.String())
	}
	for _, field := range []string{`"max_depth": 0`, `"regular_files": 0`, `"skipped_depth_directories": 1`, `"skipped_filesystem_directories": 0`, `"skipped_pseudo_directories": 0`, `"skipped_symlinks": 0`, `"inspection_errors": 0`} {
		if !strings.Contains(output.String(), field) {
			t.Fatalf("missing scope field %s: %s", field, output.String())
		}
	}
}
