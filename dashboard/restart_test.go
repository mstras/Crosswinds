package main

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"
)

type fakeRun struct{ calls [][]string }

func (f *fakeRun) run(_ context.Context, name string, args ...string) error {
	f.calls = append(f.calls, append([]string{name}, args...))
	return nil
}

func testRestarter(mod func(*watchdogConfig)) (*Restarter, *fakeRun) {
	cfg := watchdogConfig{
		Enabled: true, Scans: 3, Grace: 5 * time.Minute, Cooldown: 15 * time.Minute,
		MaxCooldown: 6 * time.Hour, Ignore: map[string]bool{},
		ServiceDir: "/run/service", SvcCommand: "s6-svc",
	}
	if mod != nil {
		mod(&cfg)
	}
	r := NewRestarter(cfg)
	f := &fakeRun{}
	r.run = f.run
	return r, f
}

func status(uptime float64, devs ...Device) Status {
	return Status{
		Services: []ServiceStatus{
			{Key: "aircast", Enabled: true, Process: ProcInfo{Running: true, Uptime: uptime}},
			{Key: "airupnp", Enabled: true, Process: ProcInfo{Running: true, Uptime: uptime}},
		},
		Devices: devs,
	}
}

var (
	tvUnbridged = Device{Name: "Living Room TV", Service: "aircast", OnNetwork: true, State: "unbridged"}
	tvBridged   = Device{Name: "Living Room TV", Service: "aircast", OnNetwork: true, Bridged: true, State: "idle"}
	kitchenPlay = Device{Name: "Kitchen", Service: "aircast", OnNetwork: true, Bridged: true, State: "playing"}
)

func TestWatchdogRestartsAfterScans(t *testing.T) {
	r, f := testRestarter(nil)
	for i := 0; i < 2; i++ {
		r.Evaluate(status(3600, tvUnbridged))
	}
	if len(f.calls) != 0 {
		t.Fatalf("restarted too early: %v", f.calls)
	}
	r.Evaluate(status(3600, tvUnbridged))
	if len(f.calls) != 1 || f.calls[0][2] != "/run/service/svc-aircast" || f.calls[0][1] != "-r" {
		t.Fatalf("expected one aircast restart, got %v", f.calls)
	}
	if h := r.Snapshot().History; len(h) != 1 || h[0].Trigger != "auto" {
		t.Fatalf("history %+v", h)
	}
	// Within the cooldown nothing else happens, even if still unbridged.
	for i := 0; i < 5; i++ {
		r.Evaluate(status(3600, tvUnbridged))
	}
	if len(f.calls) != 1 {
		t.Fatalf("restarted during cooldown: %d calls", len(f.calls))
	}
}

func TestWatchdogGuards(t *testing.T) {
	cases := map[string]struct {
		mod    func(*watchdogConfig)
		uptime float64
		devs   []Device
	}{
		"disabled":      {func(c *watchdogConfig) { c.Enabled = false }, 3600, []Device{tvUnbridged}},
		"grace period":  {nil, 60, []Device{tvUnbridged}},
		"while playing": {nil, 3600, []Device{tvUnbridged, kitchenPlay}},
		"ignored":       {func(c *watchdogConfig) { c.Ignore["living room tv"] = true }, 3600, []Device{tvUnbridged}},
		"bridged":       {nil, 3600, []Device{tvBridged}},
	}
	for name, tc := range cases {
		r, f := testRestarter(tc.mod)
		for i := 0; i < 5; i++ {
			r.Evaluate(status(tc.uptime, tc.devs...))
		}
		if len(f.calls) != 0 {
			t.Errorf("%s: unexpected restart %v", name, f.calls)
		}
	}
}

func TestWatchdogResetsCounterWhenBridged(t *testing.T) {
	r, f := testRestarter(nil)
	r.Evaluate(status(3600, tvUnbridged))
	r.Evaluate(status(3600, tvUnbridged))
	r.Evaluate(status(3600, tvBridged))
	r.Evaluate(status(3600, tvUnbridged))
	r.Evaluate(status(3600, tvUnbridged))
	if len(f.calls) != 0 {
		t.Fatalf("counter should reset once the device is bridged")
	}
}

func TestWatchdogBackoff(t *testing.T) {
	r, _ := testRestarter(nil)
	for i := 0; i < 3; i++ {
		r.Evaluate(status(3600, tvUnbridged))
	}
	// After the restart the service is up past the grace period and the TV
	// is still unbridged: the next restart should wait twice as long.
	for i := 0; i < 3; i++ {
		r.Evaluate(status(600, tvUnbridged))
	}
	if cd := r.Snapshot().Services[0].CooldownSec; cd != int((30 * time.Minute).Seconds()) {
		t.Fatalf("cooldown = %ds, want 1800", cd)
	}

	// A restart that fixes the problem resets the cooldown.
	r2, _ := testRestarter(nil)
	for i := 0; i < 3; i++ {
		r2.Evaluate(status(3600, tvUnbridged))
	}
	r2.Evaluate(status(600, tvBridged))
	if cd := r2.Snapshot().Services[0].CooldownSec; cd != 900 {
		t.Fatalf("cooldown = %ds, want 900", cd)
	}
}

func TestManualRestartEndpoint(t *testing.T) {
	app := newTestApp(t, "")
	r, f := testRestarter(nil)
	app.restarter = r
	h := app.routes()

	if rec := do(h, "POST", "/api/services/aircast/restart", url.Values{}); rec.Code != http.StatusAccepted {
		t.Fatalf("restart = %d %s", rec.Code, rec.Body)
	}
	if len(f.calls) != 1 {
		t.Fatalf("calls %v", f.calls)
	}
	if rec := do(h, "POST", "/api/services/aircast/restart", url.Values{}); rec.Code != http.StatusTooManyRequests {
		t.Errorf("second restart = %d, want 429", rec.Code)
	}
	if rec := do(h, "POST", "/api/services/nope/restart", url.Values{}); rec.Code != http.StatusNotFound {
		t.Errorf("unknown service = %d", rec.Code)
	}
	t.Setenv("AIRUPNP_VAR", "kill")
	if rec := do(h, "POST", "/api/services/airupnp/restart", url.Values{}); rec.Code != http.StatusConflict {
		t.Errorf("disabled service = %d", rec.Code)
	}
}

func TestManualRestartRequiresAuth(t *testing.T) {
	app := newTestApp(t, "pw")
	app.restarter, _ = testRestarter(nil)
	if rec := do(app.routes(), "POST", "/api/services/aircast/restart", url.Values{}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated restart = %d", rec.Code)
	}
}
