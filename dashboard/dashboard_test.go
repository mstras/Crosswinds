package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func writeLog(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendLog(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
}

func TestServiceLogCast(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "aircast")
	writeLog(t, dir, "current", ""+
		"2026-11-30 12:00:00.000000000  [AirConnect-AIRCAST] Launching AIRCAST ...\n"+
		"2026-11-30 12:00:00.100000000  [12:00:00.100] main:959 Starting aircast version: 1.12.4\n"+
		"2026-11-30 12:00:01.000000000  [12:00:01.000] AddCastDevice:680 [0x5581aa]: adding renderer (Living Room - Speaker - 192.168.1.20:8009) mac:AABB caps:5\n"+
		"2026-11-30 12:00:01.000000000  [12:00:01.000] AddCastDevice:680 [0x5581bb]: adding renderer (Kitchen display - 192.168.1.21:8009) mac:AABB caps:5\n")

	l := NewServiceLog("aircast", base)
	l.Poll()
	s := l.Snapshot()
	if s.Version != "1.12.4" {
		t.Errorf("version = %q", s.Version)
	}
	if len(s.Renderers) != 2 {
		t.Fatalf("renderers = %d, want 2", len(s.Renderers))
	}
	if r := s.Renderers[1]; r.Name != "Living Room - Speaker" || r.IP != "192.168.1.20" || r.Port != 8009 || r.State != "idle" {
		t.Errorf("unexpected renderer %+v", r)
	}

	// Playback, then a partial line that only completes on the next poll.
	appendLog(t, filepath.Join(dir, "current"),
		"2026-11-30 12:01:00.000000000  [12:01:00] raop_cb:208 [0x5581aa]: Play\n"+
			"2026-11-30 12:01:01.000000000  [12:01:01] cast:302 [0x5581aa]: Cast play")
	l.Poll()
	appendLog(t, filepath.Join(dir, "current"), "ing\n")
	l.Poll()
	if got := findRenderer(l, "Living Room - Speaker").State; got != "playing" {
		t.Errorf("state = %q, want playing", got)
	}

	// Rotation: current is renamed to an archive and a new current appears.
	if err := os.Rename(filepath.Join(dir, "current"), filepath.Join(dir, "@400000006745abcd.s")); err != nil {
		t.Fatal(err)
	}
	appendLog(t, filepath.Join(dir, "@400000006745abcd.s"), "2026-11-30 12:02:00.000000000  [x] y:1 [0x5581aa]: Stop\n")
	writeLog(t, dir, "current", "2026-11-30 12:03:00.000000000  [x] y:1 [0x5581bb]: removing renderer (Kitchen display)\n")
	l.Poll()
	if got := findRenderer(l, "Living Room - Speaker").State; got != "idle" {
		t.Errorf("after rotation state = %q, want idle", got)
	}
	if len(l.Snapshot().Renderers) != 1 {
		t.Errorf("Kitchen display should have been removed")
	}

	// A relaunch clears the device list.
	appendLog(t, filepath.Join(dir, "current"), "2026-11-30 12:04:00.000000000  [AirConnect-AIRCAST] Launching AIRCAST ...\n")
	l.Poll()
	s = l.Snapshot()
	if len(s.Renderers) != 0 || s.Launches != 2 {
		t.Errorf("after relaunch: %d renderers, %d launches", len(s.Renderers), s.Launches)
	}
	if n := len(l.Tail(3)); n != 3 {
		t.Errorf("tail = %d lines", n)
	}
}

func TestServiceLogUPnPAndArchiveReplay(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "airupnp")
	writeLog(t, dir, "@4000000000000001.s", "2026-11-30 11:00:00.000000000  [t] f:1048 [0xbeef]: adding renderer (Office Sonos) with mac 1234ABCD\n")
	writeLog(t, dir, "current", "2026-11-30 11:00:05.000000000  [t] f:527 [0xbeef]: uPNP playing\n")
	l := NewServiceLog("airupnp", base)
	l.Poll()
	r := findRenderer(l, "Office Sonos")
	if r.State != "playing" {
		t.Errorf("state = %q", r.State)
	}
	appendLog(t, filepath.Join(dir, "current"), "2026-11-30 11:00:09.000000000  [t] f:713 [0xbeef]: removing unresponsive player (Office Sonos)\n")
	l.Poll()
	if len(l.Snapshot().Renderers) != 0 {
		t.Error("expected removal")
	}
}

func findRenderer(l *ServiceLog, name string) Renderer {
	for _, r := range l.Snapshot().Renderers {
		if r.Name == name {
			return r
		}
	}
	return Renderer{}
}

func TestParseDNS(t *testing.T) {
	// Build a response: PTR answer + SRV/TXT/A additionals with compression.
	msg := make([]byte, 12)
	binary.BigEndian.PutUint16(msg[2:], 0x8400)
	binary.BigEndian.PutUint16(msg[4:], 1)  // QDCOUNT
	binary.BigEndian.PutUint16(msg[6:], 1)  // ANCOUNT
	binary.BigEndian.PutUint16(msg[10:], 3) // ARCOUNT
	svcOff := len(msg)
	msg = append(msg, buildQuery("_googlecast._tcp.local", dnsTypePTR)[12:]...) // question
	rr := func(nameBytes []byte, typ uint16, data []byte) {
		msg = append(msg, nameBytes...)
		msg = binary.BigEndian.AppendUint16(msg, typ)
		msg = binary.BigEndian.AppendUint16(msg, 1)
		msg = binary.BigEndian.AppendUint32(msg, 120)
		msg = binary.BigEndian.AppendUint16(msg, uint16(len(data)))
		msg = append(msg, data...)
	}
	ptr := func(off int) []byte { return []byte{0xC0 | byte(off>>8), byte(off)} }
	instData := append([]byte{4}, "Den1"...)
	instData = append(instData, ptr(svcOff)...)
	rr(ptr(svcOff), dnsTypePTR, instData)
	instOff := len(msg) - len(instData)
	srv := []byte{0, 0, 0, 0, 0x1F, 0x49}
	srv = append(srv, append([]byte{4}, "host"...)...)
	srv = append(srv, append([]byte{5}, "local"...)...)
	srv = append(srv, 0)
	rr(ptr(instOff), dnsTypeSRV, srv)
	txt := append([]byte{7}, "fn=Den!"...)
	txt = append(txt, append([]byte{7}, "md=Nest"...)...)
	rr(ptr(instOff), dnsTypeTXT, txt)
	rr(append(append([]byte{4}, "host"...), append(append([]byte{5}, "local"...), 0)...), dnsTypeA, []byte{10, 0, 0, 9})

	rrs, err := parseDNS(msg)
	if err != nil {
		t.Fatal(err)
	}
	if len(rrs) != 4 {
		t.Fatalf("got %d records", len(rrs))
	}
	if rrs[0].Target != "Den1._googlecast._tcp.local" {
		t.Errorf("ptr target %q", rrs[0].Target)
	}
	if rrs[1].Port != 8009 || rrs[1].Target != "host.local" {
		t.Errorf("srv %+v", rrs[1])
	}
	if rrs[2].TXT["fn"] != "Den!" || rrs[2].TXT["md"] != "Nest" {
		t.Errorf("txt %+v", rrs[2].TXT)
	}
	if rrs[3].IP.String() != "10.0.0.9" {
		t.Errorf("a %v", rrs[3].IP)
	}
}

func TestFindProcess(t *testing.T) {
	root := t.TempDir()
	writeLog(t, root, "uptime", "1000.00 2000.00\n")
	writeLog(t, filepath.Join(root, "42"), "comm", "aircast-docker\n")
	writeLog(t, filepath.Join(root, "42"), "stat", "42 (aircast-docker) S 1 42 42 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 50000 0 0\n")
	writeLog(t, filepath.Join(root, "42"), "status", "Name:\taircast-docker\nVmRSS:\t   5120 kB\n")
	p := findProcess(root, "aircast-docker")
	if !p.Running || p.PID != 42 || p.RSSKB != 5120 || p.Uptime != 500 {
		t.Errorf("unexpected %+v", p)
	}
	if findProcess(root, "airupnp-docker").Running {
		t.Error("airupnp should not be running")
	}
}
