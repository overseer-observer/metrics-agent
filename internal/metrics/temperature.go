package metrics

import (
	"bytes"
	"context"
	"encoding/csv"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// gpuQueryFunc reads NVIDIA temperatures. Tests replace it; nil skips NVIDIA.
type gpuQueryFunc func(ctx context.Context) ([]GPU, error)

type hwmonTemp struct {
	index   int
	label   string
	celsius float64
	has     bool
}

type hwmonChip struct {
	dir   string
	name  string
	temps []hwmonTemp
}

// cpuTemp returns one Celsius value: the hottest Intel package, otherwise AMD Tctl,
// otherwise the x86 package zone, otherwise the hottest core. Board, disk and ACPI
// zones are ignored. No sensor yields nil, not zero.
func (c *Collector) cpuTemp() *float64 {
	chips := c.hwmonChips()
	if t, ok := maxLabeled(chips, "coretemp", func(_, label string) bool { return label == "Package id 0" }); ok {
		return &t
	}
	if t, ok := maxLabeled(chips, "k10temp", func(_, label string) bool { return label == "Tctl" }); ok {
		return &t
	}
	if t, ok := c.thermalZoneTemp("x86_pkg_temp"); ok {
		return &t
	}
	if t, ok := maxLabeled(chips, "", func(chip, label string) bool {
		if chip == "coretemp" && strings.HasPrefix(label, "Core ") {
			return true
		}
		return chip == "k10temp" && label == "Tdie"
	}); ok {
		return &t
	}
	return nil
}

func (c *Collector) gpus(ctx context.Context) []GPU {
	var out []GPU
	if c.gpuQuery != nil {
		nv, err := c.gpuQuery(ctx)
		if err != nil {
			c.warnOnce("gpu.nvidia", "nvidia-smi failed", err)
		} else {
			delete(c.logged, "gpu.nvidia")
			out = append(out, nv...)
		}
	}
	out = append(out, c.amdGPUs()...)
	if len(out) == 0 {
		return nil
	}
	return out
}

func (c *Collector) amdGPUs() []GPU {
	var out []GPU
	for _, ch := range c.hwmonChips() {
		if ch.name != "amdgpu" {
			continue
		}
		temp, ok := amdEdge(ch)
		if !ok {
			continue
		}
		id := c.pciSlot(ch.dir)
		if id == "" {
			id = ch.dir
		}
		out = append(out, GPU{ID: id, Name: "amdgpu", Temp: temp})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	for i := range out {
		out[i].Index = i
	}
	return out
}

func amdEdge(ch hwmonChip) (float64, bool) {
	best := -1
	for i, t := range ch.temps {
		if t.label == "edge" {
			return t.celsius, true
		}
		if best < 0 || t.index < ch.temps[best].index {
			best = i
		}
	}
	if best < 0 {
		return 0, false
	}
	return ch.temps[best].celsius, true
}

func queryNvidiaSMI(ctx context.Context) ([]GPU, error) {
	const bin = "/usr/bin/nvidia-smi"
	if _, err := os.Stat(bin); err != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultStatfsTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin,
		"--query-gpu=index,uuid,name,temperature.gpu",
		"--format=csv,noheader,nounits")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseNvidiaCSV(out)
}

func parseNvidiaCSV(raw []byte) ([]GPU, error) {
	r := csv.NewReader(bytes.NewReader(raw))
	r.TrimLeadingSpace = true
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	var out []GPU
	for _, row := range rows {
		if len(row) < 4 {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(row[0]))
		if err != nil {
			continue
		}
		temp, err := strconv.ParseFloat(strings.TrimSpace(row[3]), 64)
		if err != nil {
			continue
		}
		out = append(out, GPU{
			Index: idx,
			ID:    strings.TrimSpace(row[1]),
			Name:  strings.TrimSpace(row[2]),
			Temp:  round2(temp),
		})
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func maxLabeled(chips []hwmonChip, chip string, match func(name, label string) bool) (float64, bool) {
	found := false
	var max float64
	for _, ch := range chips {
		if chip != "" && ch.name != chip {
			continue
		}
		for _, t := range ch.temps {
			if !match(ch.name, t.label) {
				continue
			}
			if !found || t.celsius > max {
				max = t.celsius
				found = true
			}
		}
	}
	return max, found
}

func (c *Collector) hwmonChips() []hwmonChip {
	base := filepath.Join(c.root, "sys/class/hwmon")
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var chips []hwmonChip
	for _, e := range entries {
		if !e.IsDir() && e.Type()&os.ModeSymlink == 0 {
			continue
		}
		rel := filepath.Join("sys/class/hwmon", e.Name())
		nameRaw, err := c.read(filepath.Join(rel, "name"))
		if err != nil {
			continue
		}
		chips = append(chips, hwmonChip{
			dir:   rel,
			name:  strings.TrimSpace(string(nameRaw)),
			temps: c.hwmonTemps(rel),
		})
	}
	return chips
}

func (c *Collector) hwmonTemps(rel string) []hwmonTemp {
	entries, err := os.ReadDir(filepath.Join(c.root, rel))
	if err != nil {
		return nil
	}
	byIndex := map[int]*hwmonTemp{}
	var order []int
	for _, e := range entries {
		idx, kind, ok := tempFile(e.Name())
		if !ok {
			continue
		}
		t := byIndex[idx]
		if t == nil {
			t = &hwmonTemp{index: idx}
			byIndex[idx] = t
			order = append(order, idx)
		}
		switch kind {
		case "label":
			raw, err := c.read(filepath.Join(rel, e.Name()))
			if err == nil {
				t.label = strings.TrimSpace(string(raw))
			}
		case "input":
			if v, ok := c.milliCelsius(filepath.Join(rel, e.Name())); ok {
				t.celsius = v
				t.has = true
			}
		}
	}
	var temps []hwmonTemp
	for _, idx := range order {
		t := *byIndex[idx]
		if t.has {
			temps = append(temps, t)
		}
	}
	return temps
}

func tempFile(name string) (index int, kind string, ok bool) {
	if !strings.HasPrefix(name, "temp") {
		return 0, "", false
	}
	rest := strings.TrimPrefix(name, "temp")
	n, kind, found := strings.Cut(rest, "_")
	if !found || (kind != "input" && kind != "label") {
		return 0, "", false
	}
	index, err := strconv.Atoi(n)
	if err != nil {
		return 0, "", false
	}
	return index, kind, true
}

func (c *Collector) milliCelsius(rel string) (float64, bool) {
	raw, err := c.read(rel)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(string(raw)), 64)
	if err != nil {
		return 0, false
	}
	return round2(n / 1000), true
}

func (c *Collector) thermalZoneTemp(kind string) (float64, bool) {
	dir := filepath.Join(c.root, "sys/class/thermal")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, false
	}
	found := false
	var max float64
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "thermal_zone") {
			continue
		}
		base := filepath.Join("sys/class/thermal", e.Name())
		raw, err := c.read(filepath.Join(base, "type"))
		if err != nil || strings.TrimSpace(string(raw)) != kind {
			continue
		}
		v, ok := c.milliCelsius(filepath.Join(base, "temp"))
		if !ok {
			continue
		}
		if !found || v > max {
			max = v
			found = true
		}
	}
	return max, found
}

func (c *Collector) pciSlot(hwmonRel string) string {
	raw, err := c.read(filepath.Join(hwmonRel, "device/uevent"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		slot, ok := strings.CutPrefix(line, "PCI_SLOT_NAME=")
		if ok {
			return strings.TrimSpace(slot)
		}
	}
	return ""
}
