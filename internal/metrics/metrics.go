// Package metrics samples machine load and splits it into user vs workload,
// so a scheduler can see how busy the machine is *without* its own jobs.
//
// TODO: thermals and power.
package metrics

import (
	"runtime"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/process"
)

// Bucket is CPU and GPU in percent of the whole machine, memory as a fraction of RAM.
// With absolute values on (report.absolute), it also carries the same load in
// machine units, so a receiver needn't know the machine's capacity.
type Bucket struct {
	CPU     float64 `json:"cpu"`
	GPU     float64 `json:"gpu"`
	MemUsed float64 `json:"mem_used"`

	CPUCores    *float64 `json:"cpu_cores,omitempty"`     // logical CPUs busy (cpu% × threads)
	MemBytes    *uint64  `json:"mem_bytes,omitempty"`     // resident memory
	GPUMemBytes *uint64  `json:"gpu_mem_bytes,omitempty"` // VRAM in use (total bucket only: no per-process VRAM)
}

// Capacity is what the machine has: the denominators of the fractions.
type Capacity struct {
	CPUThreads int      `json:"cpu_threads"`
	CPUCores   int      `json:"cpu_cores,omitempty"` // physical, when known
	CPUModel   string   `json:"cpu_model,omitempty"`
	MemBytes   uint64   `json:"mem_bytes"`
	SwapBytes  uint64   `json:"swap_bytes,omitempty"`
	GPUs       []GPUCap `json:"gpus,omitempty"`
}

type GPUCap struct {
	Name     string `json:"name,omitempty"`
	MemBytes uint64 `json:"mem_bytes,omitempty"` // VRAM, when the OS reports it
}

type Workload struct {
	Bucket
	ByTag map[string]Bucket `json:"by_tag,omitempty"`
}

type Sample struct {
	Total    Bucket   `json:"total"`
	User     Bucket   `json:"user"`
	Workload Workload `json:"workload"`
	GPUs     []GPU    `json:"gpus,omitempty"`
	Load1    float64  `json:"load1,omitempty"`
	MemTotal uint64   `json:"mem_total"`
	CPUs     int      `json:"cpus"`
	Capacity Capacity `json:"capacity"`
	// Attribution says how the user/workload split was made for GPU:
	// "exact" (per-process counters) or "none" (all GPU load counts as user).
	Attribution struct {
		GPU string `json:"gpu"`
	} `json:"attribution"`
}

// OwnerFunc tells the collector which workload (if any) owns a PID.
type OwnerFunc func(pid int) (tag string, ok bool)

// Collector keeps per-process CPU times between samples to compute rates.
type Collector struct {
	prevCPU  map[int32]float64
	prevAt   time.Time
	gpu      gpuReader
	absolute bool
	static   Capacity // CPU part, read once
}

// NewCollector: absolute adds machine-unit values to every bucket.
func NewCollector(absolute bool) *Collector {
	_, _ = cpu.Percent(0, false) // prime: the next call measures since now
	c := &Collector{prevCPU: map[int32]float64{}, gpu: newGPUReader(), absolute: absolute}
	c.gpu.read() // prime rate counters
	c.static.CPUThreads = runtime.NumCPU()
	if n, err := cpu.Counts(true); err == nil && n > 0 {
		c.static.CPUThreads = n // machine-wide, like cpu% (NumCPU follows process affinity)
	}
	if n, err := cpu.Counts(false); err == nil && n > 0 {
		c.static.CPUCores = n
	}
	if info, err := cpu.Info(); err == nil && len(info) > 0 {
		c.static.CPUModel = strings.TrimSpace(info[0].ModelName)
	}
	return c
}

// Collect samples the machine. owner may be nil when there are no workloads.
func (c *Collector) Collect(owner OwnerFunc) Sample {
	s := Sample{CPUs: c.cpus()}
	if pct, err := cpu.Percent(0, false); err == nil && len(pct) > 0 {
		s.Total.CPU = round1(pct[0])
	}
	var usedBytes uint64
	vm, err := mem.VirtualMemory()
	if err == nil {
		s.MemTotal, usedBytes = vm.Total, vm.Used
		s.Total.MemUsed = round3(vm.UsedPercent / 100)
	}
	if l, err := load.Avg(); err == nil {
		s.Load1 = l.Load1
	}
	gpus, gpuPID := c.gpu.read()
	s.GPUs, s.Total.GPU = gpus, round1(meanUtil(gpus))
	s.Attribution.GPU = attribution(gpus, gpuPID != nil)
	if owner != nil && s.MemTotal > 0 {
		s.Workload = c.workload(owner, float64(s.MemTotal), gpuPID, len(gpus))
	}
	s.User = Bucket{
		CPU:     round1(max(0, s.Total.CPU-s.Workload.CPU)),
		GPU:     round1(max(0, s.Total.GPU-s.Workload.GPU)),
		MemUsed: round3(max(0, s.Total.MemUsed-s.Workload.MemUsed)),
	}
	s.Capacity = c.capacity(s.MemTotal, gpus)
	if c.absolute {
		c.addAbsolute(&s, usedBytes, gpus)
	}
	return s
}

// cpus is the machine's logical CPU count, the base of every CPU percentage
// (the machine-wide one comes from the OS and ignores process affinity).
func (c *Collector) cpus() int {
	if c.static.CPUThreads > 0 {
		return c.static.CPUThreads
	}
	return runtime.NumCPU()
}

func (c *Collector) capacity(memTotal uint64, gpus []GPU) Capacity {
	cp := c.static
	cp.MemBytes = memTotal
	if sw, err := mem.SwapMemory(); err == nil {
		cp.SwapBytes = sw.Total
	}
	for _, g := range gpus {
		cp.GPUs = append(cp.GPUs, GPUCap{Name: g.Name, MemBytes: g.MemTotal})
	}
	return cp
}

// addAbsolute fills the machine-unit fields. Memory is derived from the
// fractions for user and workload (they're split that way), so the three
// buckets stay consistent: user + workload = total.
func (c *Collector) addAbsolute(s *Sample, usedBytes uint64, gpus []GPU) {
	threads := float64(s.Capacity.CPUThreads)
	abs := func(b *Bucket, memBytes uint64) {
		cores := round2(b.CPU / 100 * threads)
		b.CPUCores, b.MemBytes = &cores, &memBytes
	}
	frac := func(f float64) uint64 { return uint64(f * float64(s.MemTotal)) }
	abs(&s.Total, usedBytes)
	var vram uint64
	for _, g := range gpus {
		vram += g.MemUsed
	}
	if vram > 0 {
		s.Total.GPUMemBytes = &vram
	}
	abs(&s.Workload.Bucket, frac(s.Workload.MemUsed))
	abs(&s.User, usedBytes-min(usedBytes, frac(s.Workload.MemUsed)))
	for tag, b := range s.Workload.ByTag {
		abs(&b, frac(b.MemUsed))
		s.Workload.ByTag[tag] = b
	}
}

func (c *Collector) workload(owner OwnerFunc, memTotal float64, gpuPID map[int]float64, nGPU int) Workload {
	now := time.Now()
	elapsed := now.Sub(c.prevAt).Seconds()
	first := c.prevAt.IsZero()
	c.prevAt = now

	w := Workload{ByTag: map[string]Bucket{}}
	pids, _ := process.Pids()
	cur := map[int32]float64{}
	for _, pid := range pids {
		tag, ok := owner(int(pid))
		if !ok {
			continue
		}
		p, err := process.NewProcess(pid)
		if err != nil {
			continue
		}
		b := w.ByTag[tag]
		if t, err := p.Times(); err == nil {
			cur[pid] = t.User + t.System
			if prev, seen := c.prevCPU[pid]; seen && !first && elapsed > 0 {
				b.CPU += (cur[pid] - prev) / elapsed / float64(c.cpus()) * 100
			}
		}
		if mi, err := p.MemoryInfo(); err == nil {
			b.MemUsed += float64(mi.RSS) / memTotal
		}
		if nGPU > 0 {
			b.GPU += gpuPID[int(pid)] / float64(nGPU)
		}
		w.ByTag[tag] = b
	}
	c.prevCPU = cur

	for tag, b := range w.ByTag {
		b.CPU, b.GPU, b.MemUsed = round1(b.CPU), round1(min(100, b.GPU)), round3(b.MemUsed)
		w.ByTag[tag] = b
		w.CPU += b.CPU
		w.GPU += b.GPU
		w.MemUsed += b.MemUsed
	}
	w.CPU, w.GPU, w.MemUsed = round1(w.CPU), round1(min(100, w.GPU)), round3(w.MemUsed)
	return w
}

// attribution: "exact" when every GPU's load is split by process, "partial"
// when only some are (e.g. NVIDIA next to AMD/Intel on Linux: the others'
// load all counts as user), "none" when none are.
func attribution(gpus []GPU, perPID bool) string {
	n := 0
	for _, g := range gpus {
		if g.perPID {
			n++
		}
	}
	switch {
	case !perPID || n == 0:
		return "none"
	case n < len(gpus):
		return "partial"
	}
	return "exact"
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }
func round2(f float64) float64 { return float64(int64(f*100+0.5)) / 100 }
func round3(f float64) float64 { return float64(int64(f*1000+0.5)) / 1000 }
