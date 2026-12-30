package stats

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/mem"
)

// gpuInfo 是各平台 GPU 探测结果的统一结构。
type gpuInfo struct {
	Name     string
	Vendor   string // nvidia | amd | intel | apple | other
	Util     float64
	MemUsed  uint64
	MemTotal uint64
	Shared   bool // 显存与系统内存共享（核显 / 统一内存）
}

func (g gpuInfo) toMap() map[string]any {
	return map[string]any{
		"name":      g.Name,
		"util":      round1(g.Util),
		"mem_used":  g.MemUsed,
		"mem_total": g.MemTotal,
		"vendor":    g.Vendor,
		"shared":    g.Shared,
	}
}

// gpuScore 决定多显卡时展示哪一块：独立显卡优先于核显，同档次按厂商。
func gpuScore(g gpuInfo) int {
	score := 0
	if !g.Shared {
		score += 10
	}
	switch g.Vendor {
	case "nvidia":
		score += 4
	case "amd":
		score += 3
	case "apple":
		score += 2
	case "intel":
		score += 1
	}
	return score
}

func bestGPU(list []gpuInfo) map[string]any {
	if len(list) == 0 {
		return nil
	}
	best := list[0]
	for _, g := range list[1:] {
		if gpuScore(g) > gpuScore(best) {
			best = g
		}
	}
	return best.toMap()
}

func normVendor(s string) string {
	l := strings.ToLower(s)
	switch {
	case strings.Contains(l, "nvidia"):
		return "nvidia"
	case strings.Contains(l, "amd"), strings.Contains(l, "radeon"), strings.Contains(l, "ati"):
		return "amd"
	case strings.Contains(l, "intel"):
		return "intel"
	case strings.Contains(l, "apple"):
		return "apple"
	}
	return "other"
}

func vendorLabel(v string) string {
	switch v {
	case "nvidia":
		return "NVIDIA GPU"
	case "amd":
		return "AMD Radeon"
	case "intel":
		return "Intel Graphics"
	case "apple":
		return "Apple GPU"
	}
	return "GPU"
}

// gpuPoll 缓存非 NVIDIA 平台的轮询结果，避免每次页面刷新都启动探测进程。
func (c *Collector) gpuPoll() map[string]any {
	c.gpuMu.Lock()
	if c.gpuPollSet && time.Since(c.gpuPollAt) < 1500*time.Millisecond {
		data := c.gpuPollData
		c.gpuMu.Unlock()
		return data
	}
	c.gpuMu.Unlock()

	var data map[string]any
	switch runtime.GOOS {
	case "darwin":
		data = c.gpuDarwin()
	case "linux":
		data = bestGPU(readLinuxGPUs("/sys/class/drm"))
	case "windows":
		data = gpuWindows()
	}

	c.gpuMu.Lock()
	c.gpuPollAt = time.Now()
	c.gpuPollSet = true
	c.gpuPollData = data
	c.gpuMu.Unlock()
	return data
}

// ---------------------------------------------------------------- macOS

type macDisplayGPU struct {
	Name      string
	Vendor    string
	VRAMTotal uint64
	Shared    bool
}

func (c *Collector) macDisplays() []macDisplayGPU {
	c.spOnce.Do(func() {
		out, err := exec.Command("system_profiler", "SPDisplaysDataType", "-json").Output()
		if err == nil {
			c.spGPUs = parseMacDisplays(out)
		}
	})
	return c.spGPUs
}

func parseMacMem(s string) uint64 {
	fields := strings.Fields(strings.ToUpper(strings.TrimSpace(s)))
	if len(fields) < 2 {
		return 0
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	var mult float64
	switch fields[1] {
	case "TB":
		mult = 1 << 40
	case "GB":
		mult = 1 << 30
	case "MB":
		mult = 1 << 20
	case "KB":
		mult = 1 << 10
	default:
		mult = 1
	}
	return uint64(v * mult)
}

func parseMacDisplays(data []byte) []macDisplayGPU {
	var root struct {
		Items []map[string]any `json:"SPDisplaysDataType"`
	}
	if json.Unmarshal(data, &root) != nil {
		return nil
	}
	out := make([]macDisplayGPU, 0, len(root.Items))
	for _, m := range root.Items {
		if t, _ := m["sppci_device_type"].(string); t != "" && t != "spdisplays_gpu" {
			continue
		}
		name, _ := m["sppci_model"].(string)
		vendorStr, _ := m["spdisplays_vendor"].(string)
		vendor := normVendor(vendorStr + " " + name)
		if vendor == "other" && name == "" {
			continue
		}
		d := macDisplayGPU{Name: name, Vendor: vendor}
		if s, _ := m["spdisplays_vram_shared"].(string); s != "" {
			d.Shared = true
			d.VRAMTotal = parseMacMem(s)
		} else if s, _ := m["spdisplays_vram"].(string); s != "" {
			d.VRAMTotal = parseMacMem(s)
		} else if s, _ := m["_spdisplays_vram"].(string); s != "" {
			d.VRAMTotal = parseMacMem(s)
		}
		if d.Name == "" {
			d.Name = vendorLabel(vendor)
		}
		out = append(out, d)
	}
	return out
}

func fieldNum(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return v, true
		case json.Number:
			if f, err := v.Float64(); err == nil {
				return f, true
			}
		case int:
			return float64(v), true
		}
	}
	return 0, false
}

// parseMacAccelerators 解析 `ioreg -c IOAccelerator -a | plutil -convert json` 的结果。
func parseMacAccelerators(data []byte, displays []macDisplayGPU) []gpuInfo {
	var accs []map[string]any
	if json.Unmarshal(data, &accs) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []gpuInfo
	for _, a := range accs {
		cls, _ := a["IOClass"].(string)
		if cls == "" || seen[cls] {
			continue
		}
		seen[cls] = true
		ps, _ := a["PerformanceStatistics"].(map[string]any)
		if len(ps) == 0 {
			continue
		}
		vendor := normVendor(cls + " " + strAny(a["MetalPluginName"]) + " " + strAny(a["IOPersonalityPublisher"]))
		if vendor == "other" {
			vendor = normVendor(strAny(a["IOGLBundleName"]))
		}
		util, _ := fieldNum(ps, "Device Utilization %", "GPU Activity(%)", "Device Utilization % at cur p-state", "Device Unit 0 Utilization %")
		ded, _ := fieldNum(ps, "inUseVidMemoryBytes")
		sysMem, _ := fieldNum(ps, "inUseSysMemoryBytes")
		gartUsed, _ := fieldNum(ps, "gartUsedBytes")
		gartSize, _ := fieldNum(ps, "gartSizeBytes")

		shared := vendor == "intel" || vendor == "apple"
		var used uint64
		if shared {
			if sysMem > 0 {
				used = uint64(sysMem)
			} else if gartUsed > 0 {
				used = uint64(gartUsed)
			}
		} else if ded > 0 {
			used = uint64(ded)
		} else if sysMem > 0 {
			used = uint64(sysMem)
		}

		var disp *macDisplayGPU
		if vendor != "other" {
			for i := range displays {
				if displays[i].Vendor == vendor {
					disp = &displays[i]
					break
				}
			}
		}
		g := gpuInfo{Name: vendorLabel(vendor), Vendor: vendor, Util: util, MemUsed: used, Shared: shared}
		if disp != nil {
			g.Name = disp.Name
			g.Vendor = disp.Vendor
			g.Shared = g.Shared || disp.Shared
			g.MemTotal = disp.VRAMTotal
		}
		if g.MemTotal == 0 && g.Shared {
			if gartSize > 0 {
				g.MemTotal = uint64(gartSize)
			} else if vm, err := mem.VirtualMemory(); err == nil {
				g.MemTotal = vm.Total
			}
		}
		out = append(out, g)
	}
	return out
}

func strAny(v any) string {
	s, _ := v.(string)
	return s
}

func (c *Collector) gpuDarwin() map[string]any {
	raw, err := exec.Command("ioreg", "-r", "-d", "1", "-w", "0", "-c", "IOAccelerator", "-a").Output()
	if err != nil || len(raw) == 0 {
		return nil
	}
	cmd := exec.Command("plutil", "-convert", "json", "-o", "-", "-")
	cmd.Stdin = bytes.NewReader(raw)
	data, err := cmd.Output()
	if err != nil {
		return nil
	}
	return bestGPU(parseMacAccelerators(data, c.macDisplays()))
}

// ---------------------------------------------------------------- Linux

func readSysTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readSysUint(path string) uint64 {
	v, err := strconv.ParseUint(readSysTrim(path), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func readLinuxGPUs(root string) []gpuInfo {
	vendors, _ := filepath.Glob(filepath.Join(root, "card*", "device", "vendor"))
	var out []gpuInfo
	for _, vp := range vendors {
		dir := filepath.Dir(vp)
		id := strings.ToLower(readSysTrim(vp))
		if id != "0x1002" { // 目前只补充 AMD（NVIDIA 走 nvidia-smi）
			continue
		}
		util, _ := strconv.ParseFloat(readSysTrim(filepath.Join(dir, "gpu_busy_percent")), 64)
		used := readSysUint(filepath.Join(dir, "mem_info_vram_used"))
		total := readSysUint(filepath.Join(dir, "mem_info_vram_total"))
		shared := false
		if total == 0 {
			used = readSysUint(filepath.Join(dir, "mem_info_gtt_used"))
			total = readSysUint(filepath.Join(dir, "mem_info_gtt_total"))
			shared = total > 0
		}
		name := readSysTrim(filepath.Join(dir, "product_name"))
		if name == "" {
			name = "AMD Radeon"
		}
		out = append(out, gpuInfo{Name: name, Vendor: "amd", Util: util, MemUsed: used, MemTotal: total, Shared: shared})
	}
	return out
}

// ---------------------------------------------------------------- Windows

const winGPUScript = `
$ErrorActionPreference = 'SilentlyContinue'
$vc = @(Get-CimInstance Win32_VideoController | Where-Object { $_.Name -notmatch 'Microsoft Basic|Remote Display' })
$mem = @(Get-CimInstance Win32_PerfFormattedData_GPUPerformanceCounters_GPUAdapterMemory)
$eng = @(Get-CimInstance Win32_PerfFormattedData_GPUPerformanceCounters_GPUEngine)
$res = @()
for ($i = 0; $i -lt $mem.Count; $i++) {
  $m = $mem[$i]
  $luid = ''
  if ($m.Name -match 'luid_(0x[0-9A-Fa-f]+_0x[0-9A-Fa-f]+)') { $luid = $Matches[1] }
  $byEng = @{}
  foreach ($e in $eng) {
    if ($luid -eq '' -or $e.Name -notmatch [regex]::Escape($luid)) { continue }
    $t = 'misc'
    if ($e.Name -match 'engtype_([^_]+)') { $t = $Matches[1] }
    $byEng[$t] = [double]$byEng[$t] + [double]$e.UtilizationPercentage
  }
  $u = 0.0
  foreach ($v in $byEng.Values) { if ($v -gt $u) { $u = $v } }
  if ($u -gt 100) { $u = 100 }
  $name = ''
  $ram = 0.0
  if ($i -lt $vc.Count -and $vc[$i]) { $name = [string]$vc[$i].Name; $ram = [double]$vc[$i].AdapterRAM }
  $res += [pscustomobject]@{
    name = $name; util = [math]::Round($u, 1)
    mem_used = [double]$m.DedicatedUsage + [double]$m.SharedUsage
    mem_dedicated = [double]$m.DedicatedUsage; mem_shared = [double]$m.SharedUsage
    mem_total = $ram
  }
}
if ($res.Count -gt 0) { ConvertTo-Json -InputObject @($res) -Compress }
`

func gpuWindows() map[string]any {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", winGPUScript)
	cmd.SysProcAttr = hiddenAttr()
	out, err := cmd.Output()
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return nil
	}
	return bestGPU(parseWindowsGPUs(out))
}

func parseWindowsGPUs(data []byte) []gpuInfo {
	var rows []struct {
		Name         string  `json:"name"`
		Util         float64 `json:"util"`
		MemUsed      float64 `json:"mem_used"`
		MemDedicated float64 `json:"mem_dedicated"`
		MemShared    float64 `json:"mem_shared"`
		MemTotal     float64 `json:"mem_total"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		var one struct {
			Name         string  `json:"name"`
			Util         float64 `json:"util"`
			MemUsed      float64 `json:"mem_used"`
			MemDedicated float64 `json:"mem_dedicated"`
			MemShared    float64 `json:"mem_shared"`
			MemTotal     float64 `json:"mem_total"`
		}
		if err2 := json.Unmarshal(data, &one); err2 != nil {
			return nil
		}
		rows = append(rows, one)
	}
	var out []gpuInfo
	for _, r := range rows {
		vendor := normVendor(r.Name)
		shared := r.MemDedicated == 0 && r.MemShared > 0
		total := uint64(r.MemTotal)
		if shared && total == 0 {
			if vm, err := mem.VirtualMemory(); err == nil {
				total = vm.Total
			}
		}
		name := r.Name
		if name == "" {
			name = vendorLabel(vendor)
		}
		out = append(out, gpuInfo{
			Name: name, Vendor: vendor, Util: r.Util,
			MemUsed: uint64(r.MemUsed), MemTotal: total, Shared: shared,
		})
	}
	return out
}
