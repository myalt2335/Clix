package main

import (
	"fmt"
	"os"
	"runtime/pprof"
)

func vlx3StartProfile() func() {
	path := os.Getenv("VLX3_CPUPROF")
	if path == "" {
		return func() {}
	}
	f, err := os.Create(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[-] VLX3_CPUPROF:", err)
		return func() {}
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		fmt.Fprintln(os.Stderr, "[-] VLX3_CPUPROF:", err)
		f.Close()
		return func() {}
	}
	return func() { pprof.StopCPUProfile(); f.Close() }
}
