package main

// Follows the s6-log directories written by log-aircast / log-airupnp and
// rebuilds AirConnect's view of the world from its log lines: which
// renderers it has bridged to AirPlay and what each one is doing.

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const logRingSize = 500

type Renderer struct {
	ID        string    `json:"-"`
	Name      string    `json:"name"`
	IP        string    `json:"ip,omitempty"`
	Port      int       `json:"port,omitempty"`
	State     string    `json:"state"` // idle | connecting | playing | paused
	Added     time.Time `json:"added"`
	LastEvent time.Time `json:"last_event"`
}

type LogLine struct {
	Time time.Time `json:"time"`
	Text string    `json:"text"`
}

type ServiceLog struct {
	Key string
	dir string

	mu        sync.Mutex
	file      *os.File
	info      os.FileInfo
	partial   []byte
	started   bool
	renderers map[string]*Renderer
	version   string
	launches  int
	lastLine  time.Time
	ring      []LogLine
	ringNext  int
}

func NewServiceLog(key, baseDir string) *ServiceLog {
	return &ServiceLog{Key: key, dir: filepath.Join(baseDir, key), renderers: map[string]*Renderer{}}
}

var (
	reS6Stamp   = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?)\s+`)
	reLaunch    = regexp.MustCompile(`\[AirConnect-AIR(?:CAST|UPNP)\] Launching`)
	reVersion   = regexp.MustCompile(`Starting (?:aircast|airupnp) version: (\S+)`)
	reAddCast   = regexp.MustCompile(`\[(\S+?)\]: adding renderer \((.+) - ([0-9.]+):(\d+)\)`)
	reAddUPnP   = regexp.MustCompile(`\[(\S+?)\]: adding renderer \((.+)\) with mac`)
	reRemove    = regexp.MustCompile(`\[(\S+?)\]: removing (?:renderer|unresponsive player) \(`)
	reDevEvent  = regexp.MustCompile(`\[(\S+?)\]: (.+)$`)
	stampLayout = []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999"}
)

// Poll reads anything new from the log directory. Called periodically.
func (s *ServiceLog) Poll() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.started {
		// First run: replay rotated archives (oldest first) so devices
		// discovered before the dashboard started are not missed.
		s.started = true
		archives, _ := filepath.Glob(filepath.Join(s.dir, "@*.s"))
		sort.Strings(archives)
		for _, a := range archives {
			if f, err := os.Open(a); err == nil {
				s.consume(f)
				f.Close()
			}
		}
		s.flushPartial()
	}

	cur := filepath.Join(s.dir, "current")
	fi, err := os.Stat(cur)
	if err != nil {
		return
	}
	if s.file != nil && !os.SameFile(fi, s.info) {
		// s6-log rotated: our handle now points at the archived file.
		s.consume(s.file)
		s.flushPartial()
		s.file.Close()
		s.file = nil
	}
	if s.file == nil {
		f, err := os.Open(cur)
		if err != nil {
			return
		}
		s.file, s.info = f, fi
	}
	if pos, err := s.file.Seek(0, io.SeekCurrent); err == nil && fi.Size() < pos {
		_, _ = s.file.Seek(0, io.SeekStart) // truncated
		s.partial = nil
	}
	s.consume(s.file)
}

func (s *ServiceLog) consume(r io.Reader) {
	data, _ := io.ReadAll(r)
	if len(data) == 0 {
		return
	}
	data = append(s.partial, data...)
	lines := strings.Split(string(data), "\n")
	last := len(lines) - 1
	s.partial = []byte(lines[last])
	for _, l := range lines[:last] {
		s.handleLine(l)
	}
}

func (s *ServiceLog) flushPartial() {
	if len(s.partial) > 0 {
		s.handleLine(string(s.partial))
		s.partial = nil
	}
}

func parseStamp(line string) (time.Time, string) {
	m := reS6Stamp.FindStringSubmatchIndex(line)
	if m == nil {
		return time.Now(), line
	}
	raw := line[m[2]:m[3]]
	for _, layout := range stampLayout {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t, line[m[1]:]
		}
	}
	return time.Now(), line[m[1]:]
}

func (s *ServiceLog) handleLine(raw string) {
	raw = strings.TrimRight(raw, "\r")
	if strings.TrimSpace(raw) == "" {
		return
	}
	ts, text := parseStamp(raw)
	s.lastLine = ts
	s.pushRing(LogLine{Time: ts, Text: text})

	switch {
	case reLaunch.MatchString(text):
		// The binary is (re)starting: it will re-announce every renderer.
		s.renderers = map[string]*Renderer{}
		s.launches++
		return
	case reVersion.MatchString(text):
		s.version = reVersion.FindStringSubmatch(text)[1]
		return
	}

	if m := reAddCast.FindStringSubmatch(text); m != nil {
		port, _ := strconv.Atoi(m[4])
		s.renderers[m[1]] = &Renderer{ID: m[1], Name: m[2], IP: m[3], Port: port, State: "idle", Added: ts, LastEvent: ts}
		return
	}
	if m := reAddUPnP.FindStringSubmatch(text); m != nil {
		s.renderers[m[1]] = &Renderer{ID: m[1], Name: m[2], State: "idle", Added: ts, LastEvent: ts}
		return
	}
	if m := reRemove.FindStringSubmatch(text); m != nil {
		delete(s.renderers, m[1])
		return
	}
	if m := reDevEvent.FindStringSubmatch(text); m != nil {
		r := s.renderers[m[1]]
		if r == nil {
			return
		}
		if st := stateFor(m[2]); st != "" {
			r.State = st
			r.LastEvent = ts
		}
	}
}

// stateFor maps AirConnect per-device log messages to a playback state.
func stateFor(msg string) string {
	switch {
	case msg == "Stream":
		return "connecting"
	case msg == "Play", msg == "Cast playing", msg == "uPNP playing":
		return "playing"
	case msg == "Cast pause", msg == "uPNP pause":
		return "paused"
	case msg == "Stop", msg == "uPNP stopped", msg == "Cast device stopped",
		msg == "Cast stopped by other remote", strings.HasPrefix(msg, "uPNP no media present"):
		return "idle"
	}
	return ""
}

func (s *ServiceLog) pushRing(l LogLine) {
	if len(s.ring) < logRingSize {
		s.ring = append(s.ring, l)
		return
	}
	s.ring[s.ringNext] = l
	s.ringNext = (s.ringNext + 1) % logRingSize
}

type ServiceLogSnapshot struct {
	Version   string
	Launches  int
	LastLine  time.Time
	Renderers []Renderer
}

func (s *ServiceLog) Snapshot() ServiceLogSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := ServiceLogSnapshot{Version: s.version, Launches: s.launches, LastLine: s.lastLine}
	for _, r := range s.renderers {
		snap.Renderers = append(snap.Renderers, *r)
	}
	sort.Slice(snap.Renderers, func(i, j int) bool {
		return strings.ToLower(snap.Renderers[i].Name) < strings.ToLower(snap.Renderers[j].Name)
	})
	return snap
}

// Tail returns up to n most recent log lines, oldest first.
func (s *ServiceLog) Tail(n int) []LogLine {
	s.mu.Lock()
	defer s.mu.Unlock()
	ordered := make([]LogLine, 0, len(s.ring))
	if len(s.ring) < logRingSize {
		ordered = append(ordered, s.ring...)
	} else {
		ordered = append(ordered, s.ring[s.ringNext:]...)
		ordered = append(ordered, s.ring[:s.ringNext]...)
	}
	if n > 0 && len(ordered) > n {
		ordered = ordered[len(ordered)-n:]
	}
	return ordered
}
