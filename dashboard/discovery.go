package main

// Network discovery of the devices AirConnect can bridge:
//   - Chromecast / Google Cast devices via mDNS (_googlecast._tcp)
//   - UPnP / DLNA / Sonos renderers via SSDP (MediaRenderer)
//   - AirPlay targets (_raop._tcp) advertised by this host, i.e. the
//     bridges AirConnect has created.
//
// Everything is sent from ephemeral ports so nothing here competes with
// AirConnect for 1900/5353 on the host network.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

type NetDevice struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Kind         string    `json:"kind"` // "cast" or "upnp"
	IP           string    `json:"ip"`
	Port         int       `json:"port,omitempty"`
	Model        string    `json:"model,omitempty"`
	Manufacturer string    `json:"manufacturer,omitempty"`
	LastSeen     time.Time `json:"last_seen"`
}

type AirPlayTarget struct {
	Name     string    `json:"name"`
	IP       string    `json:"ip"`
	Port     int       `json:"port"`
	Local    bool      `json:"local"` // advertised by this host (AirConnect)
	LastSeen time.Time `json:"last_seen"`
}

type Discovery struct {
	interval time.Duration

	mu       sync.RWMutex
	devices  map[string]*NetDevice
	airplay  map[string]*AirPlayTarget
	lastScan time.Time
	scanning bool

	trigger chan struct{}

	// OnScan, if set, is called after every completed scan.
	OnScan func()
}

func NewDiscovery(interval time.Duration) *Discovery {
	return &Discovery{
		interval: interval,
		devices:  map[string]*NetDevice{},
		airplay:  map[string]*AirPlayTarget{},
		trigger:  make(chan struct{}, 1),
	}
}

func (d *Discovery) Enabled() bool { return d.interval > 0 }

// Trigger requests an immediate scan (non-blocking).
func (d *Discovery) Trigger() {
	select {
	case d.trigger <- struct{}{}:
	default:
	}
}

func (d *Discovery) Run(ctx context.Context) {
	if !d.Enabled() {
		return
	}
	// Give AirConnect a moment to come up before the first scan.
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-d.trigger:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		d.scan(ctx)
		if d.OnScan != nil {
			d.OnScan()
		}
		timer.Reset(d.interval)
	}
}

type DiscoverySnapshot struct {
	Enabled  bool             `json:"enabled"`
	Scanning bool             `json:"scanning"`
	LastScan *time.Time       `json:"last_scan,omitempty"`
	Interval int              `json:"interval_seconds"`
	Devices  []*NetDevice     `json:"-"`
	AirPlay  []*AirPlayTarget `json:"airplay_targets"`
}

func (d *Discovery) Snapshot() DiscoverySnapshot {
	d.mu.RLock()
	defer d.mu.RUnlock()
	s := DiscoverySnapshot{Enabled: d.Enabled(), Scanning: d.scanning, Interval: int(d.interval.Seconds())}
	if !d.lastScan.IsZero() {
		t := d.lastScan
		s.LastScan = &t
	}
	for _, v := range d.devices {
		c := *v
		s.Devices = append(s.Devices, &c)
	}
	for _, v := range d.airplay {
		c := *v
		s.AirPlay = append(s.AirPlay, &c)
	}
	sort.Slice(s.AirPlay, func(i, j int) bool { return s.AirPlay[i].Name < s.AirPlay[j].Name })
	return s
}

func (d *Discovery) scan(ctx context.Context) {
	d.mu.Lock()
	d.scanning = true
	d.mu.Unlock()

	srcs := multicastSources()
	local := localIPs()
	now := time.Now()

	var wg sync.WaitGroup
	var cast, raop []mdnsInstance
	var upnp []*NetDevice
	wg.Add(3)
	go func() { defer wg.Done(); cast = mdnsBrowse(ctx, "_googlecast._tcp.local", srcs, 3*time.Second) }()
	go func() { defer wg.Done(); raop = mdnsBrowse(ctx, "_raop._tcp.local", srcs, 3*time.Second) }()
	go func() { defer wg.Done(); upnp = ssdpDiscover(ctx, srcs, 3*time.Second) }()
	wg.Wait()

	d.mu.Lock()
	defer d.mu.Unlock()
	d.scanning = false
	d.lastScan = now

	for _, in := range cast {
		name := in.TXT["fn"]
		if name == "" {
			name = in.Instance
		}
		id := in.TXT["id"]
		if id == "" {
			id = in.Instance
		}
		d.devices["cast|"+id] = &NetDevice{
			ID: id, Name: name, Kind: "cast", IP: in.IP, Port: in.Port,
			Model: in.TXT["md"], Manufacturer: "Google Cast", LastSeen: now,
		}
	}
	for _, dev := range upnp {
		dev.LastSeen = now
		d.devices["upnp|"+dev.ID] = dev
	}
	for _, in := range raop {
		// AirPlay instance names look like "AABBCCDDEEFF@Living Room+".
		name := in.Instance
		if _, after, ok := strings.Cut(name, "@"); ok {
			name = after
		}
		d.airplay[in.Instance] = &AirPlayTarget{
			Name: name, IP: in.IP, Port: in.Port, Local: local[in.IP], LastSeen: now,
		}
	}

	// Forget anything that has not answered for a few scans.
	ttl := 3 * d.interval
	if ttl < 3*time.Minute {
		ttl = 3 * time.Minute
	}
	for k, v := range d.devices {
		if now.Sub(v.LastSeen) > ttl {
			delete(d.devices, k)
		}
	}
	for k, v := range d.airplay {
		if now.Sub(v.LastSeen) > ttl {
			delete(d.airplay, k)
		}
	}
	log.Printf("discovery: %d cast, %d upnp, %d airplay targets", len(cast), len(upnp), len(raop))
}

// multicastSources returns one IPv4 address per usable interface. Binding a
// socket to an interface address makes Linux send multicast out of that
// interface. Container plumbing (veth, docker0, br-xxxx) is skipped.
func multicastSources() []net.IP {
	ifs, err := net.Interfaces()
	if err != nil {
		return []net.IP{nil}
	}
	var out []net.IP
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagMulticast == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		n := ifc.Name
		if strings.HasPrefix(n, "veth") || strings.HasPrefix(n, "docker") || strings.HasPrefix(n, "br-") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLinkLocalUnicast() {
				out = append(out, ipn.IP.To4())
				break
			}
		}
	}
	if len(out) == 0 {
		return []net.IP{nil}
	}
	return out
}

func localIPs() map[string]bool {
	m := map[string]bool{}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			m[ipn.IP.To4().String()] = true
		}
	}
	return m
}

// ---------------------------------------------------------------- mDNS --

type mdnsInstance struct {
	Instance string
	IP       string
	Port     int
	TXT      map[string]string
}

var mdnsGroup = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

func mdnsBrowse(ctx context.Context, service string, srcs []net.IP, wait time.Duration) []mdnsInstance {
	query := buildQuery(service, dnsTypePTR)
	suffix := "." + strings.ToLower(service)

	type acc struct {
		full string
		from string
		srv  *dnsRR
		txt  map[string]string
	}
	var mu sync.Mutex
	instances := map[string]*acc{}
	hosts := map[string]string{} // A records: host -> IP
	// get returns the accumulator for an instance (caller holds mu).
	get := func(full string, from net.IP) *acc {
		k := strings.ToLower(full)
		if instances[k] == nil {
			instances[k] = &acc{full: full, from: from.String()}
		}
		return instances[k]
	}

	var wg sync.WaitGroup
	for _, src := range srcs {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: src})
		if err != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer conn.Close()
			deadline := time.Now().Add(wait)
			if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
				deadline = dl
			}
			_ = conn.SetDeadline(deadline)
			_, _ = conn.WriteToUDP(query, mdnsGroup)
			resend := time.AfterFunc(wait/3, func() { _, _ = conn.WriteToUDP(query, mdnsGroup) })
			defer resend.Stop()

			buf := make([]byte, 9000)
			for {
				n, from, err := conn.ReadFromUDP(buf)
				if err != nil {
					return
				}
				rrs, _ := parseDNS(buf[:n])
				mu.Lock()
				for _, rr := range rrs {
					lname := strings.ToLower(rr.Name)
					switch rr.Type {
					case dnsTypePTR:
						if lname == strings.ToLower(service) && rr.Target != "" {
							get(rr.Target, from.IP)
						}
					case dnsTypeSRV:
						if strings.HasSuffix(lname, suffix) {
							r := rr
							get(rr.Name, from.IP).srv = &r
						}
					case dnsTypeTXT:
						if strings.HasSuffix(lname, suffix) {
							get(rr.Name, from.IP).txt = rr.TXT
						}
					case dnsTypeA:
						if rr.IP != nil {
							hosts[strings.ToLower(rr.Name)] = rr.IP.String()
						}
					}
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	out := make([]mdnsInstance, 0, len(instances))
	for _, a := range instances {
		name := a.full
		if len(name) > len(suffix) && strings.EqualFold(name[len(name)-len(suffix):], suffix) {
			name = name[:len(name)-len(suffix)]
		}
		in := mdnsInstance{
			Instance: name,
			IP:       a.from,
			TXT:      a.txt,
		}
		if in.TXT == nil {
			in.TXT = map[string]string{}
		}
		if a.srv != nil {
			in.Port = int(a.srv.Port)
			if ip, ok := hosts[strings.ToLower(a.srv.Target)]; ok {
				in.IP = ip
			}
		}
		out = append(out, in)
	}
	return out
}

// ---------------------------------------------------------------- SSDP --

var ssdpGroup = &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}

const ssdpSearch = "M-SEARCH * HTTP/1.1\r\n" +
	"HOST: 239.255.255.250:1900\r\n" +
	"MAN: \"ssdp:discover\"\r\n" +
	"MX: 2\r\n" +
	"ST: urn:schemas-upnp-org:device:MediaRenderer:1\r\n\r\n"

type upnpDesc struct {
	Device struct {
		FriendlyName string `xml:"friendlyName"`
		Manufacturer string `xml:"manufacturer"`
		ModelName    string `xml:"modelName"`
		UDN          string `xml:"UDN"`
	} `xml:"device"`
}

func ssdpDiscover(ctx context.Context, srcs []net.IP, wait time.Duration) []*NetDevice {
	var mu sync.Mutex
	locations := map[string]string{} // location -> USN

	var wg sync.WaitGroup
	for _, src := range srcs {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: src})
		if err != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(wait))
			_, _ = conn.WriteToUDP([]byte(ssdpSearch), ssdpGroup)
			resend := time.AfterFunc(wait/3, func() { _, _ = conn.WriteToUDP([]byte(ssdpSearch), ssdpGroup) })
			defer resend.Stop()
			buf := make([]byte, 4096)
			for {
				n, _, err := conn.ReadFromUDP(buf)
				if err != nil {
					return
				}
				resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(buf[:n])), nil)
				if err != nil {
					continue
				}
				loc := resp.Header.Get("Location")
				if loc != "" {
					mu.Lock()
					locations[loc] = resp.Header.Get("Usn")
					mu.Unlock()
				}
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()

	client := &http.Client{Timeout: 3 * time.Second}
	var out []*NetDevice
	seen := map[string]bool{}
	for loc, usn := range locations {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, loc, nil)
			if err != nil {
				return
			}
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			var desc upnpDesc
			if err := xml.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&desc); err != nil {
				return
			}
			id := desc.Device.UDN
			if id == "" {
				id, _, _ = strings.Cut(usn, "::")
			}
			host := ""
			if u, err := url.Parse(loc); err == nil {
				host = u.Hostname()
			}
			mu.Lock()
			defer mu.Unlock()
			if id == "" || seen[id] {
				return
			}
			seen[id] = true
			out = append(out, &NetDevice{
				ID: id, Name: strings.TrimSpace(desc.Device.FriendlyName), Kind: "upnp", IP: host,
				Model: desc.Device.ModelName, Manufacturer: desc.Device.Manufacturer,
			})
		}()
	}
	wg.Wait()
	return out
}
