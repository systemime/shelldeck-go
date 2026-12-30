// Package stats 采集系统与各终端的资源占用（gopsutil；GPU 支持 NVIDIA/AMD/核显，见 gpu.go）。
package stats

import (
	"bufio"
	"io"
	"math"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/process"
)

// Collector 维护进程缓存与 GPU 后台采样状态。
type Collector struct {
	mu    sync.Mutex // 保护进程缓存与进程 Percent 状态
	procs map[int]*process.Process

	smiPath string

	gpuMu      sync.Mutex
	gpuAt      time.Time
	gpuData    map[string]any
	gpuProc    *exec.Cmd
	gpuRunning bool

	gpuPollAt   time.Time
	gpuPollSet  bool
	gpuPollData map[string]any

	spOnce sync.Once
	spGPUs []macDisplayGPU
}

// NewCollector 创建采集器。
func NewCollector() *Collector {
	path, _ := exec.LookPath("nvidia-smi")
	return &Collector{
		procs:   map[int]*process.Process{},
		smiPath: path,
	}
}

func ncpu() float64 {
	n := 1
	if c, err := cpu.Counts(true); err == nil && c > 0 {
		n = c
	}
	return float64(n)
}

// getProcLocked 返回缓存的进程对象；新对象先调用 Percent(0) 建立 CPU 基线。调用方需持有 c.mu。
func (c *Collector) getProcLocked(pid int) (*process.Process, error) {
	if p := c.procs[pid]; p != nil {
		return p, nil
	}
	p, err := process.NewProcess(int32(pid))
	if err != nil {
		return nil, err
	}
	_, _ = p.Percent(0) // 首次调用建立基线
	c.procs[pid] = p
	return p, nil
}

// snapshot 单次快照获取全系统进程父子关系（pid -> ppid）。
func snapshot() map[int]int32 {
	ppids := map[int]int32{}
	ps, err := process.Processes()
	if err != nil {
		return ppids
	}
	for _, p := range ps {
		pid := int(p.Pid)
		ppid, err := p.Ppid()
		if err != nil {
			ppid = -1
		}
		ppids[pid] = ppid
	}
	return ppids
}

// childrenMap 由 pid -> ppid 建立父 -> 子列表（子 pid 升序）。
func childrenMap(ppids map[int]int32) map[int][]int {
	pids := make([]int, 0, len(ppids))
	for pid := range ppids {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	children := map[int][]int{}
	for _, pid := range pids {
		ppid := int(ppids[pid])
		if ppid >= 0 && ppid != pid {
			children[ppid] = append(children[ppid], pid)
		}
	}
	return children
}

// descendantsFrom 返回 root 的全部后代（不含 root）。
func descendantsFrom(root int, children map[int][]int) []int {
	out := []int{}
	seen := map[int]bool{root: true}
	queue := []int{root}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if seen[ch] {
				continue
			}
			seen[ch] = true
			out = append(out, ch)
			queue = append(queue, ch)
		}
	}
	return out
}

// agentProcs 把可执行文件名映射到智能体标识与展示名（与 server 的 Agent 目录一致）。
var agentProcs = map[string]struct{ key, label string }{
	"claude":       {"claude", "Claude Code"},
	"claude-code":  {"claude", "Claude Code"},
	"codex":        {"codex", "Codex"},
	"devin":        {"devin", "Devin"},
	"gemini":       {"gemini", "Gemini CLI"},
	"copilot":      {"copilot", "Copilot"},
	"cursor-agent": {"cursor", "Cursor Agent"},
	"opencode":     {"opencode", "OpenCode"},
	"pi":           {"pi", "Pi"},
	"omp":          {"omp", "OMP"},
	"aider":        {"aider", "Aider"},
	"amp":          {"amp", "Amp"},
	"qwen":         {"qwen", "Qwen Code"},
	"goose":        {"goose", "Goose"},
	"droid":        {"droid", "Droid"},
	"crush":        {"crush", "Crush"},
	"kiro-cli":     {"kiro", "Kiro"},
}

// interpreterNames 是可能通过脚本路径启动智能体的解释器；只有它们才检查 argv[1]。
var interpreterNames = map[string]bool{
	"node": true, "nodejs": true, "npx": true, "bun": true, "deno": true,
	"python": true, "python3": true, "python2": true,
}

func procBase(s string) string {
	name := strings.ToLower(filepath.Base(strings.TrimSpace(s)))
	return strings.TrimSuffix(name, ".exe")
}

// detectAgent 从进程名与命令行识别正在运行的智能体；未识别返回 nil。
func detectAgent(name string, argv []string) map[string]any {
	candidates := []string{procBase(name)}
	if len(argv) > 0 {
		argv0 := procBase(argv[0])
		candidates = append(candidates, argv0)
		if interpreterNames[argv0] && len(argv) > 1 {
			candidates = append(candidates, procBase(argv[1]))
		}
	}
	for _, cand := range candidates {
		m, ok := agentProcs[cand]
		if !ok {
			continue
		}
		out := map[string]any{"key": m.key, "label": m.label}
		if model := modelFromArgs(argv); model != "" {
			out["model"] = model
		}
		return out
	}
	return nil
}

// modelFromArgs 读取命令行里的 --model / -m 参数值。
func modelFromArgs(argv []string) string {
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if a == "--model" || a == "-m" {
			if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
				return argv[i+1]
			}
		} else if v, ok := strings.CutPrefix(a, "--model="); ok && v != "" {
			return v
		}
	}
	return ""
}

// treeResult 是单终端的进程树采集结果。
type treeResult struct {
	data map[string]any
	pids []int
}

// treeLocked 采集一个 Shell 及其所有后代的 CPU（归一化到整机）、内存与最忙子进程。
func (c *Collector) treeLocked(shellPID int, ppids map[int]int32, children map[int][]int, seen map[int]bool) *treeResult {
	if _, ok := ppids[shellPID]; !ok {
		return nil
	}
	lines := ncpu()
	pids := append([]int{shellPID}, descendantsFrom(shellPID, children)...)
	cpuSum := 0.0
	memSum := uint64(0)
	count := 0
	topName := ""
	topCPU := 0.0
	hasTop := false
	var agent map[string]any
	for _, pid := range pids {
		p, err := c.getProcLocked(pid)
		if err != nil {
			continue
		}
		raw, err := p.Percent(0)
		if err != nil {
			continue
		}
		c := raw / lines
		mi, err := p.MemoryInfo()
		if err != nil {
			continue
		}
		name, err := p.Name()
		if err != nil {
			continue
		}
		seen[pid] = true
		count++
		cpuSum += c
		memSum += mi.RSS
		if pid != shellPID && (!hasTop || c >= topCPU) {
			topName, topCPU, hasTop = name, c, true
		}
		if pid != shellPID && agent == nil {
			argv, _ := p.CmdlineSlice()
			agent = detectAgent(name, argv)
		}
	}
	var top any
	if hasTop {
		top = topName
	}
	data := map[string]any{
		"cpu":   round1(cpuSum),
		"mem":   memSum,
		"procs": count,
		"top":   top,
		"agent": agent,
	}
	return &treeResult{data: data, pids: pids}
}

// Collect 返回 {"system": {...}, "sessions": {sid: {...}}}；sessions 参数为 session id -> shell pid。
func (c *Collector) Collect(sessions map[string]int) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()

	ppids := snapshot()
	children := childrenMap(ppids)
	seen := map[int]bool{}
	per := map[string]any{}
	trees := map[string]*treeResult{}
	for sid, pid := range sessions {
		if pid <= 0 {
			continue
		}
		if tr := c.treeLocked(pid, ppids, children, seen); tr != nil {
			trees[sid] = tr
			per[sid] = tr.data
		}
	}
	if len(trees) > 0 {
		listen := listeningPorts()
		for _, tr := range trees {
			portSet := map[int]bool{}
			for _, pid := range tr.pids {
				for _, port := range listen[pid] {
					portSet[port] = true
				}
			}
			ports := make([]int, 0, len(portSet))
			for port := range portSet {
				ports = append(ports, port)
			}
			sort.Ints(ports)
			tr.data["ports"] = ports
		}
	}
	// 清理已消失进程的缓存
	for pid := range c.procs {
		if !seen[pid] {
			delete(c.procs, pid)
		}
	}

	sysCPU := 0.0
	if vals, err := cpu.Percent(0, false); err == nil && len(vals) > 0 {
		sysCPU = vals[0]
	}
	var memUsed, memTotal uint64
	if vm, err := mem.VirtualMemory(); err == nil {
		memTotal = vm.Total
		if vm.Available < vm.Total {
			memUsed = vm.Total - vm.Available
		}
	}
	return map[string]any{
		"system": map[string]any{
			"cpu":       sysCPU,
			"mem_used":  memUsed,
			"mem_total": memTotal,
			"gpu":       c.gpu(),
		},
		"sessions": per,
	}
}

// listeningPorts 返回 pid -> 监听的 TCP 端口列表。
func listeningPorts() map[int][]int {
	out := map[int][]int{}
	conns, err := gnet.Connections("tcp")
	if err != nil {
		return out
	}
	sets := map[int]map[int]bool{}
	for _, c := range conns {
		if c.Status == "LISTEN" && c.Pid > 0 && c.Laddr.Port > 0 {
			pid := int(c.Pid)
			if sets[pid] == nil {
				sets[pid] = map[int]bool{}
			}
			sets[pid][int(c.Laddr.Port)] = true
		}
	}
	for pid, set := range sets {
		ports := make([]int, 0, len(set))
		for port := range set {
			ports = append(ports, port)
		}
		sort.Ints(ports)
		out[pid] = ports
	}
	return out
}

// Processes 返回某终端 Shell 启动的全部进程（不含 Shell 本身）。
func (c *Collector) Processes(shellPID int) []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()

	out := []map[string]any{}
	ppids := snapshot()
	if _, ok := ppids[shellPID]; !ok {
		return out
	}
	children := childrenMap(ppids)
	lines := ncpu()
	for _, pid := range descendantsFrom(shellPID, children) {
		p, err := c.getProcLocked(pid)
		if err != nil {
			continue
		}
		raw, err := p.Percent(0)
		if err != nil {
			continue
		}
		mi, err := p.MemoryInfo()
		if err != nil {
			continue
		}
		name, err := p.Name()
		if err != nil {
			continue
		}
		ct, err := p.CreateTime()
		if err != nil {
			continue
		}
		cmdline, _ := p.Cmdline()
		ppid := int(ppids[pid])
		if ppid < 0 {
			if pp, err := p.Ppid(); err == nil {
				ppid = int(pp)
			} else {
				ppid = 0
			}
		}
		out = append(out, map[string]any{
			"pid":     pid,
			"ppid":    ppid,
			"name":    name,
			"cpu":     round1(raw / lines),
			"mem":     mi.RSS,
			"started": float64(ct) / 1000.0,
			"cmd":     truncateRunes(cmdline, 300),
		})
	}
	return out
}

// End 终止某终端 Shell 下的一个进程及其子进程。
// 返回值：ended | killed | not_in_terminal | gone。
// 只有该 Shell 的后代才允许终止：永远不会终止 Shell 自身、shelldeck 或系统其他进程。
func (c *Collector) End(shellPID, pid int, force bool) string {
	ppids := snapshot()
	if _, ok := ppids[shellPID]; !ok {
		return "gone"
	}
	children := childrenMap(ppids)
	inTerminal := false
	for _, p := range descendantsFrom(shellPID, children) {
		if p == pid {
			inTerminal = true
			break
		}
	}
	if !inTerminal {
		return "not_in_terminal"
	}
	groupPids := append(descendantsFrom(pid, children), pid)
	group := make([]*process.Process, 0, len(groupPids))
	for _, gp := range groupPids {
		p, err := process.NewProcess(int32(gp))
		if err != nil {
			continue
		}
		group = append(group, p)
	}
	if len(group) == 0 {
		return "gone"
	}
	for _, p := range group {
		if force {
			_ = p.Kill()
		} else {
			_ = p.Terminate()
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	var alive []*process.Process
	for {
		alive = alive[:0]
		for _, p := range group {
			if processRunning(p) {
				alive = append(alive, p)
			}
		}
		if len(alive) == 0 || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(alive) > 0 && !force {
		for _, p := range alive {
			_ = p.Kill()
		}
		return "killed"
	}
	if force {
		return "killed"
	}
	return "ended"
}

// processRunning 判断进程是否仍在运行；僵尸进程视为已结束。
func processRunning(p *process.Process) bool {
	status, err := p.Status()
	if err == nil {
		for _, s := range status {
			if s == "Z" || s == "X" || s == "x" {
				return false
			}
		}
		return true
	}
	// 部分平台（如 Windows）Status 未实现，改用 IsRunning 判断
	running, err := p.IsRunning()
	if err != nil {
		return false
	}
	return running
}

// gpu 返回主显卡指标：有 nvidia-smi 时用 NVIDIA 长期子进程，否则按平台探测 AMD/核显。
func (c *Collector) gpu() map[string]any {
	if c.smiPath == "" {
		return c.gpuPoll()
	}
	return c.gpuNVIDIA()
}

// gpuNVIDIA 使用常驻 `nvidia-smi -lms 2000` 采集 NVIDIA 指标（每次启动约 400ms CPU）。
func (c *Collector) gpuNVIDIA() map[string]any {
	c.gpuMu.Lock()
	defer c.gpuMu.Unlock()
	c.gpuAt = time.Now()
	if !c.gpuRunning {
		cmd := exec.Command(c.smiPath,
			"--query-gpu=name,utilization.gpu,memory.used,memory.total",
			"--format=csv,noheader,nounits", "-lms", "2000")
		cmd.SysProcAttr = hiddenAttr()
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil
		}
		if err := cmd.Start(); err != nil {
			return nil
		}
		c.gpuProc = cmd
		c.gpuRunning = true
		go c.watchGPU(cmd, stdout)
	}
	if c.gpuData == nil {
		return nil
	}
	return c.gpuData
}

// watchGPU 解析 nvidia-smi 的 2 秒循环输出；超过 30 秒无人轮询则停止。
func (c *Collector) watchGPU(cmd *exec.Cmd, stdout io.ReadCloser) {
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		c.gpuMu.Lock()
		stale := time.Since(c.gpuAt) > 30*time.Second
		c.gpuMu.Unlock()
		if stale {
			break
		}
		parts := strings.Split(scanner.Text(), ",")
		if len(parts) != 4 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		util, err1 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		used, err2 := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64)
		total, err3 := strconv.ParseInt(strings.TrimSpace(parts[3]), 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		data := map[string]any{
			"name":      name,
			"util":      util,
			"mem_used":  used << 20,
			"mem_total": total << 20,
			"vendor":    "nvidia",
			"shared":    false,
		}
		c.gpuMu.Lock()
		c.gpuData = data
		c.gpuMu.Unlock()
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	_ = cmd.Wait()
	c.gpuMu.Lock()
	c.gpuRunning = false
	if c.gpuProc == cmd {
		c.gpuProc = nil
	}
	c.gpuMu.Unlock()
}

// Stop 终止后台 GPU 采集进程。
func (c *Collector) Stop() {
	c.gpuMu.Lock()
	defer c.gpuMu.Unlock()
	if c.gpuProc != nil && c.gpuProc.Process != nil {
		_ = c.gpuProc.Process.Kill()
	}
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
