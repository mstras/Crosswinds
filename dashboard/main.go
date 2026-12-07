// Command crosswind serves Crosswind's web UI and JSON API showing
// whether AirConnect's services are running and which devices are bridged
// to AirPlay, playing, or merely available on the network.
//
// Usage:
//
//	crosswind serve        run the web server (default)
//	crosswind healthcheck  exit 0 if every enabled service runs
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var version = "dev" // set with -ldflags "-X main.version=..."

//go:embed web
var webFS embed.FS

type serviceDef struct {
	Key         string
	Label       string
	Description string
	Binary      string
	EnvVar      string
	DefaultArgs string
	Kind        string // device kind this service bridges
}

var serviceDefs = []serviceDef{
	{"aircast", "AirCast", "Chromecast & Google Cast", "aircast-docker", "AIRCAST_VAR", "-Z", "cast"},
	{"airupnp", "AirUPnP", "UPnP, DLNA & Sonos", "airupnp-docker", "AIRUPNP_VAR", "-Z -l 1000:2000", "upnp"},
}

type config struct {
	Bind      string
	Port      int
	LogDir    string
	ProcRoot  string
	Interval  time.Duration
	VersionAt string
	Secret    string
}

func loadConfig() config {
	c := config{
		Bind:      os.Getenv("DASHBOARD_BIND"),
		Port:      envInt("DASHBOARD_PORT", 8089),
		LogDir:    envStr("LOG_DIR", "/var/log/airconnect"),
		ProcRoot:  envStr("PROC_ROOT", "/proc"),
		Interval:  time.Duration(envInt("DISCOVERY_INTERVAL", 60)) * time.Second,
		VersionAt: envStr("AIRCONNECT_VERSION_FILE", "/app/AIRCONNECT_VERSION"),
		Secret:    envStr("DASHBOARD_SECRET_FILE", "/config/.dashboard-secret"),
	}
	if c.Interval > 0 && c.Interval < 10*time.Second {
		c.Interval = 10 * time.Second
	}
	return c
}

func envStr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(k))); err == nil {
		return v
	}
	return def
}

func serviceEnabled(d serviceDef) bool { return os.Getenv(d.EnvVar) != "kill" }

func serviceArgs(d serviceDef) string {
	if v := os.Getenv(d.EnvVar); v != "" && v != "kill" {
		return "-Z " + v
	}
	return d.DefaultArgs
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("[crosswind] ")
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "serve":
		serve(loadConfig())
	case "healthcheck":
		os.Exit(healthcheck(loadConfig()))
	case "version", "-v", "--version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "usage: %s [serve|healthcheck|version]\n", os.Args[0])
		os.Exit(2)
	}
}

func healthcheck(c config) int {
	code := 0
	for _, d := range serviceDefs {
		if !serviceEnabled(d) {
			fmt.Printf("%s: disabled\n", d.Key)
			continue
		}
		p := findProcess(c.ProcRoot, d.Binary)
		if p.Running {
			fmt.Printf("%s: running (pid %d)\n", d.Key, p.PID)
		} else {
			fmt.Printf("%s: NOT running\n", d.Key)
			code = 1
		}
	}
	return code
}

// --------------------------------------------------------------------------

type App struct {
	cfg       config
	auth      *Auth
	restarter *Restarter
	logs      map[string]*ServiceLog
	discovery *Discovery
	hostname  string
	acVersion string
}

func serve(c config) {
	app := &App{cfg: c, auth: NewAuth(c.Secret), logs: map[string]*ServiceLog{}, discovery: NewDiscovery(c.Interval)}
	app.restarter = NewRestarter(loadWatchdogConfig())
	app.discovery.OnScan = func() { app.restarter.Evaluate(app.buildStatus()) }
	if wc := app.restarter.cfg; wc.Enabled && app.discovery.Enabled() {
		log.Printf("auto-restart on: after %d scans unbridged, %s grace, %s cooldown", wc.Scans, wc.Grace, wc.Cooldown)
	}
	if app.auth.Enabled {
		log.Printf("sign-in required (user %q)", app.auth.username)
	} else {
		log.Printf("WARNING: no DASHBOARD_PASSWORD set; the dashboard is open to anyone on the network")
	}
	app.hostname, _ = os.Hostname()
	if b, err := os.ReadFile(c.VersionAt); err == nil {
		app.acVersion = strings.TrimSpace(string(b))
	}
	for _, d := range serviceDefs {
		app.logs[d.Key] = NewServiceLog(d.Key, c.LogDir)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go app.followLogs(ctx)
	go app.discovery.Run(ctx)

	srv := &http.Server{
		Addr:              net.JoinHostPort(c.Bind, strconv.Itoa(c.Port)),
		Handler:           app.routes(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	log.Printf("listening on http://%s (discovery every %s)", srv.Addr, c.Interval)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func (a *App) followLogs(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		for _, l := range a.logs {
			l.Poll()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	req := a.auth.Require
	files := http.FileServerFS(static)
	mux.Handle("GET /", req(files))
	// Icons are public so the sign-in page can show them.
	mux.Handle("GET /favicon.svg", files)
	mux.Handle("GET /apple-touch-icon.png", files)
	mux.Handle("GET /api/status", req(http.HandlerFunc(a.handleStatus)))
	mux.Handle("GET /api/logs", req(http.HandlerFunc(a.handleLogs)))
	mux.Handle("POST /api/scan", req(http.HandlerFunc(a.handleScan)))
	mux.Handle("POST /api/services/{key}/restart", req(http.HandlerFunc(a.handleRestart)))
	mux.HandleFunc("GET /login", a.auth.handleLoginPage)
	mux.HandleFunc("POST /login", a.auth.handleLogin)
	mux.HandleFunc("POST /logout", a.auth.handleLogout)
	mux.HandleFunc("GET /healthz", a.handleHealth)
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; form-action 'self'")
		h.ServeHTTP(w, r)
	})
}

// ----------------------------------------------------------------- API --

type ServiceStatus struct {
	Key         string    `json:"key"`
	Label       string    `json:"label"`
	Description string    `json:"description"`
	Enabled     bool      `json:"enabled"`
	Args        string    `json:"args"`
	Process     ProcInfo  `json:"process"`
	Version     string    `json:"version,omitempty"`
	Restarts    int       `json:"restarts"`
	Bridged     int       `json:"bridged"`
	Playing     int       `json:"playing"`
	LastLog     time.Time `json:"last_log,omitzero"`
}

type Device struct {
	Name         string     `json:"name"`
	Kind         string     `json:"kind"`
	Service      string     `json:"service"`
	IP           string     `json:"ip,omitempty"`
	Port         int        `json:"port,omitempty"`
	Model        string     `json:"model,omitempty"`
	Manufacturer string     `json:"manufacturer,omitempty"`
	Bridged      bool       `json:"bridged"`
	State        string     `json:"state"` // playing|paused|connecting|idle|unbridged
	AirPlayName  string     `json:"airplay_name,omitempty"`
	OnNetwork    bool       `json:"on_network"`
	Added        *time.Time `json:"added,omitempty"`
	LastEvent    *time.Time `json:"last_event,omitempty"`
	LastSeen     *time.Time `json:"last_seen,omitempty"`
	MissingScans int        `json:"missing_scans,omitempty"` // consecutive scans seen but not bridged
}

type Summary struct {
	Bridged    int `json:"bridged"`
	Playing    int `json:"playing"`
	OnNetwork  int `json:"on_network"`
	NotBridged int `json:"not_bridged"`
}

type AuthInfo struct {
	Enabled bool   `json:"enabled"`
	User    string `json:"user,omitempty"`
}

type Status struct {
	GeneratedAt       time.Time         `json:"generated_at"`
	Auth              AuthInfo          `json:"auth"`
	Hostname          string            `json:"hostname"`
	AirConnectVersion string            `json:"airconnect_version,omitempty"`
	DashboardVersion  string            `json:"dashboard_version"`
	Healthy           bool              `json:"healthy"`
	Services          []ServiceStatus   `json:"services"`
	Devices           []Device          `json:"devices"`
	Summary           Summary           `json:"summary"`
	Discovery         DiscoverySnapshot `json:"discovery"`
	Watchdog          *WatchdogStatus   `json:"watchdog,omitempty"`
}

func normName(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func (a *App) buildStatus() Status {
	st := Status{
		GeneratedAt:       time.Now(),
		Hostname:          a.hostname,
		AirConnectVersion: a.acVersion,
		DashboardVersion:  version,
		Healthy:           true,
		Devices:           []Device{},
	}
	disc := a.discovery.Snapshot()
	st.Discovery = disc

	// AirPlay names advertised by this host, keyed by the name without the
	// default "+" suffix AirConnect appends.
	airplay := map[string]string{}
	for _, t := range disc.AirPlay {
		if t.Local {
			airplay[normName(strings.TrimSuffix(t.Name, "+"))] = t.Name
		}
	}

	byKey := map[string]*Device{}
	var order []string
	add := func(key string, d Device) *Device {
		if existing, ok := byKey[key]; ok {
			return existing
		}
		dd := d
		byKey[key] = &dd
		order = append(order, key)
		return &dd
	}

	for _, def := range serviceDefs {
		ss := ServiceStatus{
			Key: def.Key, Label: def.Label, Description: def.Description,
			Enabled: serviceEnabled(def), Args: serviceArgs(def),
		}
		if ss.Enabled {
			ss.Process = findProcess(a.cfg.ProcRoot, def.Binary)
			if !ss.Process.Running {
				st.Healthy = false
			}
		}
		snap := a.logs[def.Key].Snapshot()
		ss.Version = snap.Version
		if snap.Launches > 1 {
			ss.Restarts = snap.Launches - 1
		}
		ss.LastLog = snap.LastLine
		if st.AirConnectVersion == "" {
			st.AirConnectVersion = snap.Version
		}
		// Bridged devices are only meaningful while the process is up.
		if ss.Enabled && ss.Process.Running {
			for _, r := range snap.Renderers {
				added, ev := r.Added, r.LastEvent
				d := add(def.Kind+"|"+normName(r.Name), Device{
					Name: r.Name, Kind: def.Kind, Service: def.Key, IP: r.IP, Port: r.Port,
					Bridged: true, State: r.State, Added: &added, LastEvent: &ev,
				})
				d.AirPlayName = airplay[normName(r.Name)]
				ss.Bridged++
				if r.State == "playing" {
					ss.Playing++
				}
			}
		}
		st.Services = append(st.Services, ss)
	}

	for _, nd := range disc.Devices {
		if nd.Name == "" {
			continue
		}
		seen := nd.LastSeen
		svc := "aircast"
		if nd.Kind == "upnp" {
			svc = "airupnp"
		}
		d := add(nd.Kind+"|"+normName(nd.Name), Device{
			Name: nd.Name, Kind: nd.Kind, Service: svc, State: "unbridged",
		})
		d.OnNetwork = true
		d.LastSeen = &seen
		if d.IP == "" {
			d.IP = nd.IP
		}
		if d.Port == 0 {
			d.Port = nd.Port
		}
		d.Model, d.Manufacturer = nd.Model, nd.Manufacturer
	}

	if a.restarter != nil {
		ws := a.restarter.Snapshot()
		ws.Enabled = ws.Enabled && a.discovery.Enabled()
		st.Watchdog = &ws
		for _, d := range byKey {
			d.MissingScans = ws.MissingScan[d.Service+"|"+normName(d.Name)]
		}
	}

	rank := map[string]int{"playing": 0, "connecting": 1, "paused": 2, "idle": 3, "unbridged": 4}
	for _, k := range order {
		d := *byKey[k]
		st.Devices = append(st.Devices, d)
		if d.Bridged {
			st.Summary.Bridged++
		} else {
			st.Summary.NotBridged++
		}
		if d.State == "playing" {
			st.Summary.Playing++
		}
		if d.OnNetwork {
			st.Summary.OnNetwork++
		}
	}
	sort.SliceStable(st.Devices, func(i, j int) bool {
		a, b := st.Devices[i], st.Devices[j]
		if rank[a.State] != rank[b.State] {
			return rank[a.State] < rank[b.State]
		}
		return normName(a.Name) < normName(b.Name)
	})
	return st
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *App) handleStatus(w http.ResponseWriter, r *http.Request) {
	st := a.buildStatus()
	st.Auth = AuthInfo{Enabled: a.auth.Enabled, User: a.auth.User(r)}
	writeJSON(w, http.StatusOK, st)
}

func (a *App) handleLogs(w http.ResponseWriter, r *http.Request) {
	svc := r.URL.Query().Get("service")
	l, ok := a.logs[svc]
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown service"})
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	if n <= 0 || n > logRingSize {
		n = 200
	}
	writeJSON(w, http.StatusOK, map[string]any{"service": svc, "lines": l.Tail(n)})
}

func (a *App) handleScan(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
		return
	}
	if !a.discovery.Enabled() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "discovery is disabled (DISCOVERY_INTERVAL=0)"})
		return
	}
	a.discovery.Trigger()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "scan started"})
}

// handleHealth stays public for monitoring; details only for signed-in users.
func (a *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	st := a.buildStatus()
	code := http.StatusOK
	if !st.Healthy {
		code = http.StatusServiceUnavailable
	}
	if a.auth.Enabled && a.auth.User(r) == "" {
		writeJSON(w, code, map[string]any{"healthy": st.Healthy})
		return
	}
	writeJSON(w, code, map[string]any{"healthy": st.Healthy, "services": st.Services})
}

func (a *App) handleRestart(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
		return
	}
	key := r.PathValue("key")
	var def *serviceDef
	for i := range serviceDefs {
		if serviceDefs[i].Key == key {
			def = &serviceDefs[i]
		}
	}
	if def == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown service"})
		return
	}
	if !serviceEnabled(*def) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": def.Label + " is disabled"})
		return
	}
	if err := a.restarter.Manual(key, a.auth.User(r)); err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, errTooSoon) {
			code = http.StatusTooManyRequests
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "restarting " + key})
}
