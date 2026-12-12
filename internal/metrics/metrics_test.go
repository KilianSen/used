package metrics

import (
	"encoding/json"
	"testing"
)

func TestAbsolute(t *testing.T) {
	c := &Collector{absolute: true}
	s := Sample{MemTotal: 1000, Capacity: Capacity{CPUThreads: 8}}
	s.Total = Bucket{CPU: 50, MemUsed: 0.6}
	s.Workload = Workload{Bucket: Bucket{CPU: 25, MemUsed: 0.2}, ByTag: map[string]Bucket{"job": {CPU: 25, MemUsed: 0.2}}}
	s.User = Bucket{CPU: 25, MemUsed: 0.4}
	c.addAbsolute(&s, 600, []GPU{{MemUsed: 300, MemTotal: 1000}})

	if *s.Total.CPUCores != 4 || *s.Workload.CPUCores != 2 || *s.User.CPUCores != 2 {
		t.Errorf("cores: total %v workload %v user %v", *s.Total.CPUCores, *s.Workload.CPUCores, *s.User.CPUCores)
	}
	if *s.Total.MemBytes != 600 || *s.Workload.MemBytes != 200 || *s.User.MemBytes != 400 {
		t.Errorf("mem: total %d workload %d user %d", *s.Total.MemBytes, *s.Workload.MemBytes, *s.User.MemBytes)
	}
	if *s.Total.GPUMemBytes != 300 || s.User.GPUMemBytes != nil {
		t.Errorf("vram: total %v user %v", s.Total.GPUMemBytes, s.User.GPUMemBytes)
	}
	if b := s.Workload.ByTag["job"]; b.MemBytes == nil || *b.MemBytes != 200 {
		t.Errorf("by tag: %+v", b)
	}
}

func TestAbsoluteOffByDefault(t *testing.T) {
	b, _ := json.Marshal(Bucket{CPU: 1})
	if string(b) != `{"cpu":1,"gpu":0,"mem_used":0}` {
		t.Errorf("payload changed without the option: %s", b)
	}
}

func TestCollectReportsCapacity(t *testing.T) {
	c := NewCollector(true)
	s := c.Collect(nil)
	if s.Capacity.CPUThreads < 1 || s.Capacity.MemBytes == 0 || s.Total.CPUCores == nil || s.Total.MemBytes == nil {
		t.Fatalf("capacity %+v total %+v", s.Capacity, s.Total)
	}
	out, _ := json.Marshal(struct {
		Capacity Capacity `json:"capacity"`
		Total    Bucket   `json:"total"`
	}{s.Capacity, s.Total})
	t.Logf("%s", out)
}

func TestAttribution(t *testing.T) {
	nv, amd := GPU{perPID: true}, GPU{}
	for _, c := range []struct {
		gpus   []GPU
		perPID bool
		want   string
	}{
		{[]GPU{nv}, true, "exact"},
		{[]GPU{nv, amd}, true, "partial"},
		{[]GPU{amd}, false, "none"},
		{nil, false, "none"},
	} {
		if got := attribution(c.gpus, c.perPID); got != c.want {
			t.Errorf("%v: %s, want %s", c.gpus, got, c.want)
		}
	}
}
