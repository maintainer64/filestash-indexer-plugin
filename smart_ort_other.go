//go:build !windows || !amd64

package main

import "errors"

type ortRuntime struct{}
type cpuTimes struct{}

func (*ortRuntime) close() {}
func (*ortRuntime) infer(string, string, []smartTensor, []string) ([][]float32, error) {
	return nil, errors.New("neural models require Windows x64")
}
func (*smartEngine) busy() bool { return false }
