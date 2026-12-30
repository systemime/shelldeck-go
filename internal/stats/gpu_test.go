package stats

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseMacDisplays(t *testing.T) {
	data := []byte(`{"SPDisplaysDataType":[
		{"sppci_model":"Intel UHD Graphics 630","spdisplays_vendor":"Intel","spdisplays_vram_shared":"1536 MB","sppci_device_type":"spdisplays_gpu"},
		{"sppci_model":"AMD Radeon Pro 5500M","spdisplays_vendor":"sppci_vendor_amd","spdisplays_vram":"8 GB","sppci_device_type":"spdisplays_gpu"}
	]}`)
	got := parseMacDisplays(data)
	if len(got) != 2 {
		t.Fatalf("displays = %+v", got)
	}
	if got[0].Vendor != "intel" || !got[0].Shared || got[0].VRAMTotal != 1536<<20 {
		t.Errorf("intel display = %+v", got[0])
	}
	if got[1].Vendor != "amd" || got[1].Shared || got[1].VRAMTotal != 8<<30 {
		t.Errorf("amd display = %+v", got[1])
	}
}

func TestParseMacAccelerators(t *testing.T) {
	data := []byte(`[
		{"IOClass":"AMDRadeonX6000_GraphicsAccelerator","PerformanceStatistics":{"Device Utilization %":29,"inUseVidMemoryBytes":1436844032,"vramFreeBytes":3683155968}},
		{"IOClass":"AMDRadeonX6000_GraphicsAccelerator","PerformanceStatistics":{"Device Utilization %":31,"inUseVidMemoryBytes":1436844032}},
		{"IOClass":"IntelAccelerator","PerformanceStatistics":{"Device Utilization %":9,"inUseSysMemoryBytes":92397584,"gartUsedBytes":161312768,"gartSizeBytes":7516192768}}
	]`)
	displays := []macDisplayGPU{
		{Name: "Intel UHD Graphics 630", Vendor: "intel", VRAMTotal: 1536 << 20, Shared: true},
		{Name: "AMD Radeon Pro 5500M", Vendor: "amd", VRAMTotal: 8 << 30},
	}
	got := parseMacAccelerators(data, displays)
	if len(got) != 2 {
		t.Fatalf("accelerators = %+v", got)
	}
	best := bestGPU(got)
	if best["name"] != "AMD Radeon Pro 5500M" || best["vendor"] != "amd" || best["shared"] != false {
		t.Errorf("best = %+v", best)
	}
	if best["util"] != 29.0 || best["mem_used"] != uint64(1436844032) || best["mem_total"] != uint64(8<<30) {
		t.Errorf("amd metrics = %+v", best)
	}
	// 无 system_profiler 数据时核显仍应按共享内存回退
	all := parseMacAccelerators([]byte(`[{"IOClass":"IntelAccelerator","PerformanceStatistics":{"Device Utilization %":9,"inUseSysMemoryBytes":92397584,"gartSizeBytes":7516192768}}]`), nil)
	if len(all) != 1 || !all[0].Shared || all[0].MemTotal != 7516192768 || all[0].Name != "Intel Graphics" {
		t.Errorf("intel fallback = %+v", all)
	}
}

func TestReadLinuxGPUs(t *testing.T) {
	root := t.TempDir()
	card := filepath.Join(root, "card0", "device")
	if err := os.MkdirAll(card, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, val string) {
		if err := os.WriteFile(filepath.Join(card, name), []byte(val+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("vendor", "0x1002")
	write("product_name", "AMD Radeon RX 6800")
	write("gpu_busy_percent", "42")
	write("mem_info_vram_used", "1073741824")
	write("mem_info_vram_total", "17179869184")

	apu := filepath.Join(root, "card1", "device")
	if err := os.MkdirAll(apu, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, val := range map[string]string{"vendor": "0x1002", "gpu_busy_percent": "7", "mem_info_gtt_used": "536870912", "mem_info_gtt_total": "8589934592"} {
		if err := os.WriteFile(filepath.Join(apu, name), []byte(val+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 非 AMD 应跳过
	other := filepath.Join(root, "card2", "device")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "vendor"), []byte("0x8086\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := readLinuxGPUs(root)
	if len(got) != 2 {
		t.Fatalf("gpus = %+v", got)
	}
	if g := got[0]; g.Vendor != "amd" || g.Util != 42 || g.MemUsed != 1<<30 || g.MemTotal != 16<<30 || g.Shared || g.Name != "AMD Radeon RX 6800" {
		t.Errorf("discrete = %+v", g)
	}
	if g := got[1]; !g.Shared || g.MemTotal != 8<<30 || g.MemUsed != 512<<20 || g.Name != "AMD Radeon" {
		t.Errorf("apu = %+v", g)
	}
}

func TestParseWindowsGPUs(t *testing.T) {
	data := []byte(`[
		{"name":"AMD Radeon RX 7900 XTX","util":55.5,"mem_used":2147483648,"mem_dedicated":2147483648,"mem_shared":0,"mem_total":17179869184},
		{"name":"Intel(R) UHD Graphics","util":12,"mem_used":268435456,"mem_dedicated":0,"mem_shared":268435456,"mem_total":0}
	]`)
	got := parseWindowsGPUs(data)
	if len(got) != 2 {
		t.Fatalf("gpus = %+v", got)
	}
	best := bestGPU(got)
	if best["name"] != "AMD Radeon RX 7900 XTX" || best["vendor"] != "amd" || best["shared"] != false || best["mem_total"] != uint64(16<<30) {
		t.Errorf("best = %+v", best)
	}
	if g := got[1]; !g.Shared || g.Vendor != "intel" || g.MemTotal == 0 {
		t.Errorf("intel = %+v", g)
	}
}
