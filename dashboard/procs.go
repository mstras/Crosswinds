package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// clockTicks is USER_HZ, which is 100 on every Linux platform we target.
const clockTicks = 100

type ProcInfo struct {
	Running bool    `json:"running"`
	PID     int     `json:"pid,omitempty"`
	Uptime  float64 `json:"uptime_seconds,omitempty"`
	RSSKB   int64   `json:"rss_kb,omitempty"`
}

// findProcess looks for a process whose comm matches name.
func findProcess(procRoot, name string) ProcInfo {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return ProcInfo{}
	}
	if len(name) > 15 { // the kernel truncates comm to 15 chars
		name = name[:15]
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(procRoot, e.Name(), "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != name {
			continue
		}
		info := ProcInfo{Running: true, PID: pid}
		info.Uptime = processUptime(procRoot, e.Name())
		info.RSSKB = processRSS(procRoot, e.Name())
		return info
	}
	return ProcInfo{}
}

func processUptime(procRoot, pid string) float64 {
	stat, err := os.ReadFile(filepath.Join(procRoot, pid, "stat"))
	if err != nil {
		return 0
	}
	// Fields after the ")" that closes comm start at field 3 (state);
	// starttime is field 22.
	s := string(stat)
	idx := strings.LastIndexByte(s, ')')
	if idx < 0 {
		return 0
	}
	fields := strings.Fields(s[idx+1:])
	if len(fields) < 20 {
		return 0
	}
	start, err := strconv.ParseFloat(fields[19], 64)
	if err != nil {
		return 0
	}
	up, err := os.ReadFile(filepath.Join(procRoot, "uptime"))
	if err != nil {
		return 0
	}
	sys, err := strconv.ParseFloat(strings.Fields(string(up))[0], 64)
	if err != nil {
		return 0
	}
	if u := sys - start/clockTicks; u > 0 {
		return u
	}
	return 0
}

func processRSS(procRoot, pid string) int64 {
	status, err := os.ReadFile(filepath.Join(procRoot, pid, "status"))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			f := strings.Fields(line)
			if len(f) >= 2 {
				v, _ := strconv.ParseInt(f[1], 10, 64)
				return v
			}
		}
	}
	return 0
}
