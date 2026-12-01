package main

// Service restarts, manual (dashboard button) and automatic (watchdog).
//
// The watchdog runs after every network scan. If a Cast/UPnP device keeps
// showing up on the network but AirConnect has not bridged it for several
// scans in a row, the service responsible for it is restarted, which makes
// AirConnect rediscover everything. Guards:
//   - grace period after a service starts (discovery takes a while)
//   - never while something on that service is playing/connecting/paused
//   - cooldown between automatic restarts, doubling (up to a cap) when a
//     restart did not fix the problem, so a device AirConnect will never
//     bridge cannot cause a restart loop
//   - AUTO_RESTART_IGNORE for devices you have excluded on purpose

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	restartHistorySize = 20
	manualMinInterval  = 10 * time.Second
)

type RestartEvent struct {
	Time    time.Time `json:"time"`
	Service string    `json:"service"`
	Trigger string    `json:"trigger"` // "manual" | "auto"
	Reason  string    `json:"reason"`
	User    string    `json:"user,omitempty"`
	Error   string    `json:"error,omitempty"`
}

type watchdogConfig struct {
	Enabled     bool
	Scans       int
	Grace       time.Duration
	Cooldown    time.Duration
	MaxCooldown time.Duration
	Ignore      map[string]bool // normalized device names
	ServiceDir  string
	SvcCommand  string
}

func loadWatchdogConfig() watchdogConfig {
	c := watchdogConfig{
		Enabled:     !isOff(envStr("AUTO_RESTART", "true")),
		Scans:       envInt("AUTO_RESTART_SCANS", 3),
		Grace:       time.Duration(envInt("AUTO_RESTART_GRACE", 300)) * time.Second,
		Cooldown:    time.Duration(envInt("AUTO_RESTART_COOLDOWN", 900)) * time.Second,
		MaxCooldown: 6 * time.Hour,
		Ignore:      map[string]bool{},
		ServiceDir:  envStr("S6_SERVICE_DIR", "/run/service"),
		SvcCommand:  envStr("S6_SVC", "/command/s6-svc"),
	}
	if c.Scans < 1 {
		c.Scans = 1
	}
	if c.Cooldown < time.Minute {
		c.Cooldown = time.Minute
	}
	for _, n := range strings.Split(envStr("AUTO_RESTART_IGNORE", ""), ",") {
		if n = normName(n); n != "" {
			c.Ignore[n] = true
		}
	}
	return c
}

func isOff(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "false", "0", "no", "off":
		return true
	}
	return false
}

type svcWatch struct {
	lastAuto      time.Time
	cooldown      time.Duration
	pendingVerify map[string]bool // devices the last auto restart tried to fix
	lastManual    time.Time
}

type Restarter struct {
	cfg watchdogConfig
	run func(ctx context.Context, name string, args ...string) error

	mu      sync.Mutex
	history []RestartEvent
	svc     map[string]*svcWatch
	missing map[string]int // device key -> consecutive scans unbridged
}

func NewRestarter(cfg watchdogConfig) *Restarter {
	return &Restarter{
		cfg: cfg,
		run: func(ctx context.Context, name string, args ...string) error {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			if err != nil && len(out) > 0 {
				return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
			}
			return err
		},
		svc:     map[string]*svcWatch{},
		missing: map[string]int{},
	}
}

func (r *Restarter) watch(key string) *svcWatch {
	w := r.svc[key]
	if w == nil {
		w = &svcWatch{cooldown: r.cfg.Cooldown}
		r.svc[key] = w
	}
	return w
}

var errTooSoon = errors.New("service was restarted moments ago; wait a few seconds")

// restart asks s6 to restart svc-<key> (SIGTERM, then start again).
// Caller must hold r.mu.
func (r *Restarter) restartLocked(key, trigger, reason, user string) error {
	ev := RestartEvent{Time: time.Now(), Service: key, Trigger: trigger, Reason: reason, User: user}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := r.run(ctx, r.cfg.SvcCommand, "-r", filepath.Join(r.cfg.ServiceDir, "svc-"+key))
	if err != nil {
		ev.Error = err.Error()
		log.Printf("restart %s (%s) failed: %v", key, trigger, err)
	} else {
		log.Printf("restarted %s (%s): %s", key, trigger, reason)
	}
	r.history = append([]RestartEvent{ev}, r.history...)
	if len(r.history) > restartHistorySize {
		r.history = r.history[:restartHistorySize]
	}
	return err
}

// Manual restarts from the dashboard.
func (r *Restarter) Manual(key, user string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.watch(key)
	if time.Since(w.lastManual) < manualMinInterval {
		return errTooSoon
	}
	w.lastManual = time.Now()
	// A manual restart resets the watchdog's view of this service.
	w.pendingVerify = nil
	w.cooldown = r.cfg.Cooldown
	for k := range r.missing {
		if strings.HasPrefix(k, key+"|") {
			delete(r.missing, k)
		}
	}
	return r.restartLocked(key, "manual", "Restarted from the dashboard", user)
}

// Evaluate is called after each discovery scan with a fresh status.
func (r *Restarter) Evaluate(st Status) {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Update consecutive-miss counters for every device seen on the network.
	seen := map[string]bool{}
	for _, d := range st.Devices {
		k := d.Service + "|" + normName(d.Name)
		if !d.OnNetwork || d.Bridged || r.cfg.Ignore[normName(d.Name)] {
			delete(r.missing, k)
			continue
		}
		seen[k] = true
		r.missing[k]++
	}
	for k := range r.missing {
		if !seen[k] {
			delete(r.missing, k)
		}
	}

	for _, ss := range st.Services {
		w := r.watch(ss.Key)

		var stuck []string
		for _, d := range st.Devices {
			if d.Service == ss.Key && r.missing[ss.Key+"|"+normName(d.Name)] >= r.cfg.Scans {
				stuck = append(stuck, d.Name)
			}
		}
		sort.Strings(stuck)

		// Did the previous automatic restart fix what it set out to fix?
		if w.pendingVerify != nil && ss.Process.Running && ss.Process.Uptime >= r.cfg.Grace.Seconds() {
			// Still broken if any device it targeted is on the network but
			// unbridged right now (its miss counter restarted at zero).
			still := false
			for n := range w.pendingVerify {
				if r.missing[ss.Key+"|"+n] > 0 {
					still = true
				}
			}
			if still {
				w.cooldown = min(w.cooldown*2, r.cfg.MaxCooldown)
			} else {
				w.cooldown = r.cfg.Cooldown
			}
			w.pendingVerify = nil
		}

		if !r.cfg.Enabled || !ss.Enabled || !ss.Process.Running || len(stuck) == 0 {
			continue
		}
		if ss.Process.Uptime < r.cfg.Grace.Seconds() {
			continue
		}
		if busy(st.Devices, ss.Key) {
			continue
		}
		if !w.lastAuto.IsZero() && time.Since(w.lastAuto) < w.cooldown {
			continue
		}

		w.lastAuto = time.Now()
		w.pendingVerify = map[string]bool{}
		for _, n := range stuck {
			w.pendingVerify[normName(n)] = true
			delete(r.missing, ss.Key+"|"+normName(n))
		}
		reason := fmt.Sprintf("Not bridged for %d scans: %s", r.cfg.Scans, strings.Join(stuck, ", "))
		_ = r.restartLocked(ss.Key, "auto", reason, "")
	}
}

func busy(devs []Device, svc string) bool {
	for _, d := range devs {
		if d.Service == svc && d.Bridged && (d.State == "playing" || d.State == "connecting" || d.State == "paused") {
			return true
		}
	}
	return false
}

type WatchdogService struct {
	Key          string     `json:"key"`
	CooldownSec  int        `json:"cooldown_seconds"`
	LastAuto     *time.Time `json:"last_auto,omitempty"`
	NextEligible *time.Time `json:"next_eligible,omitempty"`
}

type WatchdogStatus struct {
	Enabled     bool              `json:"enabled"`
	Scans       int               `json:"scans"`
	GraceSec    int               `json:"grace_seconds"`
	Ignore      []string          `json:"ignore,omitempty"`
	Services    []WatchdogService `json:"services"`
	History     []RestartEvent    `json:"history"`
	MissingScan map[string]int    `json:"-"`
}

func (r *Restarter) Snapshot() WatchdogStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	ws := WatchdogStatus{
		Enabled: r.cfg.Enabled, Scans: r.cfg.Scans, GraceSec: int(r.cfg.Grace.Seconds()),
		History: append([]RestartEvent{}, r.history...), MissingScan: map[string]int{},
	}
	for n := range r.cfg.Ignore {
		ws.Ignore = append(ws.Ignore, n)
	}
	sort.Strings(ws.Ignore)
	for _, def := range serviceDefs {
		w := r.watch(def.Key)
		s := WatchdogService{Key: def.Key, CooldownSec: int(w.cooldown.Seconds())}
		if !w.lastAuto.IsZero() {
			la, ne := w.lastAuto, w.lastAuto.Add(w.cooldown)
			s.LastAuto = &la
			if ne.After(time.Now()) {
				s.NextEligible = &ne
			}
		}
		ws.Services = append(ws.Services, s)
	}
	for k, v := range r.missing {
		ws.MissingScan[k] = v
	}
	return ws
}
