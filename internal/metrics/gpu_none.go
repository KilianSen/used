//go:build !linux

package metrics

type noGPU struct{}

func (noGPU) read() ([]GPU, map[int]float64) { return nil, nil }
