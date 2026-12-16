package metrics

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func tempCollector(root string) *Collector {
	return &Collector{
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		root:   root,
		logged: map[string]bool{},
	}
}

func writeRel(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCPUTempPrefersPackageOverCoreAndACPI(t *testing.T) {
	root := t.TempDir()
	writeRel(t, root, "sys/class/hwmon/hwmon0/name", "acpitz\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp1_input", "40000\n")
	writeRel(t, root, "sys/class/hwmon/hwmon1/name", "coretemp\n")
	writeRel(t, root, "sys/class/hwmon/hwmon1/temp1_label", "Package id 0\n")
	writeRel(t, root, "sys/class/hwmon/hwmon1/temp1_input", "62000\n")
	writeRel(t, root, "sys/class/hwmon/hwmon1/temp2_label", "Core 0\n")
	writeRel(t, root, "sys/class/hwmon/hwmon1/temp2_input", "71000\n")
	writeRel(t, root, "sys/class/hwmon/hwmon2/name", "coretemp\n")
	writeRel(t, root, "sys/class/hwmon/hwmon2/temp1_label", "Package id 0\n")
	writeRel(t, root, "sys/class/hwmon/hwmon2/temp1_input", "58000\n")

	got := tempCollector(root).cpuTemp()
	if got == nil || *got != 62 {
		t.Fatalf("cpu temp = %v, want 62", got)
	}
}

func TestCPUTempK10Tctl(t *testing.T) {
	root := t.TempDir()
	writeRel(t, root, "sys/class/hwmon/hwmon0/name", "k10temp\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp1_label", "Tctl\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp1_input", "54500\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp2_label", "Tdie\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp2_input", "49000\n")

	got := tempCollector(root).cpuTemp()
	if got == nil || *got != 54.5 {
		t.Fatalf("cpu temp = %v, want 54.5", got)
	}
}

func TestCPUTempThermalZoneThenHottestCore(t *testing.T) {
	root := t.TempDir()
	writeRel(t, root, "sys/class/thermal/thermal_zone0/type", "acpitz\n")
	writeRel(t, root, "sys/class/thermal/thermal_zone0/temp", "30000\n")
	writeRel(t, root, "sys/class/thermal/thermal_zone1/type", "x86_pkg_temp\n")
	writeRel(t, root, "sys/class/thermal/thermal_zone1/temp", "66000\n")

	got := tempCollector(root).cpuTemp()
	if got == nil || *got != 66 {
		t.Fatalf("zone temp = %v, want 66", got)
	}

	root = t.TempDir()
	writeRel(t, root, "sys/class/hwmon/hwmon0/name", "coretemp\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp1_label", "Core 0\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp1_input", "41000\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp2_label", "Core 1\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp2_input", "48000\n")
	writeRel(t, root, "sys/class/hwmon/hwmon1/name", "nvme\n")
	writeRel(t, root, "sys/class/hwmon/hwmon1/temp1_input", "90000\n")

	got = tempCollector(root).cpuTemp()
	if got == nil || *got != 48 {
		t.Fatalf("core temp = %v, want 48", got)
	}
}

func TestCPUTempMissingIsNil(t *testing.T) {
	root := t.TempDir()
	writeRel(t, root, "sys/class/hwmon/hwmon0/name", "acpitz\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp1_input", "40000\n")
	if got := tempCollector(root).cpuTemp(); got != nil {
		t.Fatalf("acpi-only temp = %v, want nil", *got)
	}
	if got := tempCollector(t.TempDir()).cpuTemp(); got != nil {
		t.Fatalf("empty host temp = %v, want nil", *got)
	}
}

func TestAMDGPUUsesEdgeNotJunction(t *testing.T) {
	root := t.TempDir()
	writeRel(t, root, "sys/class/hwmon/hwmon3/name", "amdgpu\n")
	writeRel(t, root, "sys/class/hwmon/hwmon3/temp1_label", "edge\n")
	writeRel(t, root, "sys/class/hwmon/hwmon3/temp1_input", "45000\n")
	writeRel(t, root, "sys/class/hwmon/hwmon3/temp2_label", "junction\n")
	writeRel(t, root, "sys/class/hwmon/hwmon3/temp2_input", "63000\n")
	writeRel(t, root, "sys/class/hwmon/hwmon3/device/uevent", "PCI_SLOT_NAME=0000:03:00.0\n")
	writeRel(t, root, "sys/class/hwmon/hwmon1/name", "amdgpu\n")
	writeRel(t, root, "sys/class/hwmon/hwmon1/temp1_input", "51000\n")
	writeRel(t, root, "sys/class/hwmon/hwmon1/device/uevent", "PCI_ID=1002:73BF\nPCI_SLOT_NAME=0000:04:00.0\n")
	writeRel(t, root, "sys/class/hwmon/hwmon2/name", "nvme\n")
	writeRel(t, root, "sys/class/hwmon/hwmon2/temp1_input", "39000\n")

	got := tempCollector(root).amdGPUs()
	if len(got) != 2 {
		t.Fatalf("amd gpus = %+v, want 2", got)
	}
	if got[0].ID != "0000:03:00.0" || got[0].Temp != 45 || got[0].Index != 0 || got[0].Name != "amdgpu" {
		t.Fatalf("first gpu = %+v", got[0])
	}
	if got[1].ID != "0000:04:00.0" || got[1].Temp != 51 || got[1].Index != 1 {
		t.Fatalf("second gpu = %+v", got[1])
	}
}

func TestParseNvidiaCSVSkipsMissingTemp(t *testing.T) {
	raw := []byte("0, GPU-aaa, NVIDIA GeForce RTX 3080, 65\n1, GPU-bbb, \"NVIDIA, weird\", [N/A]\n")
	got, err := parseNvidiaCSV(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Index != 0 || got[0].ID != "GPU-aaa" || got[0].Temp != 65 || got[0].Name != "NVIDIA GeForce RTX 3080" {
		t.Fatalf("parsed = %+v", got)
	}
}

func TestGPUsKeepsSampleWhenNvidiaFails(t *testing.T) {
	root := t.TempDir()
	writeRel(t, root, "sys/class/hwmon/hwmon0/name", "amdgpu\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp1_label", "edge\n")
	writeRel(t, root, "sys/class/hwmon/hwmon0/temp1_input", "40000\n")
	c := tempCollector(root)
	c.gpuQuery = func(context.Context) ([]GPU, error) {
		return nil, os.ErrPermission
	}
	got := c.gpus(context.Background())
	if len(got) != 1 || got[0].Temp != 40 {
		t.Fatalf("gpus = %+v", got)
	}
	if !c.logged["gpu.nvidia"] {
		t.Fatal("nvidia failure was not logged")
	}
}
