package main

import (
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"
)

const discoveryPort = 48900

type Peer struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	IP       string    `json:"ip"`
	Port     int       `json:"port"`
	OS       string    `json:"os"`
	LastSeen time.Time `json:"-"`
}

type beaconMsg struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Port int    `json:"port"`
	OS   string `json:"os"`
}

type Discovery struct {
	selfID   string
	selfName string
	httpPort int

	mu       sync.RWMutex
	peers    map[string]Peer
	onChange func([]Peer)
	stopCh   chan struct{}
}

func NewDiscovery(selfID, selfName string, httpPort int, onChange func([]Peer)) *Discovery {
	return &Discovery{
		selfID:   selfID,
		selfName: selfName,
		httpPort: httpPort,
		peers:    make(map[string]Peer),
		onChange: onChange,
		stopCh:   make(chan struct{}),
	}
}

func (d *Discovery) Start() {
	go d.listenLoop()
	go d.broadcastLoop()
	go d.pruneLoop()
}

func (d *Discovery) Stop() {
	close(d.stopCh)
}

func (d *Discovery) Peers() []Peer {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]Peer, 0, len(d.peers))
	for _, p := range d.peers {
		out = append(out, p)
	}
	return out
}

func (d *Discovery) listenLoop() {
	addr := &net.UDPAddr{IP: net.IPv4zero, Port: discoveryPort}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return
	}
	defer conn.Close()

	buf := make([]byte, 2048)
	for {
		select {
		case <-d.stopCh:
			return
		default:
		}
		_ = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
		n, remoteAddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			continue
		}

		var msg beaconMsg
		if err := json.Unmarshal(buf[:n], &msg); err != nil {
			continue
		}
		if msg.ID == "" || msg.ID == d.selfID || msg.Port <= 0 {
			continue
		}

		d.mu.Lock()
		_, existed := d.peers[msg.ID]
		d.peers[msg.ID] = Peer{
			ID:       msg.ID,
			Name:     msg.Name,
			IP:       remoteAddr.IP.String(),
			Port:     msg.Port,
			OS:       msg.OS,
			LastSeen: time.Now(),
		}
		d.mu.Unlock()

		if !existed && d.onChange != nil {
			d.onChange(d.Peers())
		}
	}
}

func (d *Discovery) broadcastLoop() {
	payload, _ := json.Marshal(beaconMsg{
		ID:   d.selfID,
		Name: d.selfName,
		Port: d.httpPort,
		OS:   "windows",
	})

	sendOnce := func() {
		targets := getBroadcastTargets()
		for _, target := range targets {
			conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{
				IP:   target,
				Port: discoveryPort,
			})
			if err != nil {
				continue
			}
			_, _ = conn.Write(payload)
			_ = conn.Close()
		}
	}

	sendOnce()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			sendOnce()
		}
	}
}

func (d *Discovery) pruneLoop() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			changed := false
			now := time.Now()
			d.mu.Lock()
			for id, p := range d.peers {
				if now.Sub(p.LastSeen) > 8*time.Second {
					delete(d.peers, id)
					changed = true
				}
			}
			d.mu.Unlock()
			if changed && d.onChange != nil {
				d.onChange(d.Peers())
			}
		}
	}
}

func getBroadcastTargets() []net.IP {
	seen := map[string]bool{}
	var targets []net.IP

	add := func(ip net.IP) {
		ip4 := ip.To4()
		if ip4 == nil {
			return
		}
		s := ip4.String()
		if !seen[s] {
			seen[s] = true
			targets = append(targets, ip4)
		}
	}

	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				ip4 := ipNet.IP.To4()
				if ip4 == nil || ip4.IsLoopback() {
					continue
				}
				mask := ipNet.Mask
				if len(mask) == 4 {
					bcast := net.IPv4(
						ip4[0]|^mask[0],
						ip4[1]|^mask[1],
						ip4[2]|^mask[2],
						ip4[3]|^mask[3],
					)
					add(bcast)
				}
			}
		}
	}

	add(net.IPv4bcast)
	return targets
}

// GetPrimaryLocalIP returns the best LAN IPv4 address for QR code / sharing.
func GetPrimaryLocalIP() string {
	// Prefer 192.168.x.x or 10.x.x.x on non-virtual adapters.
	ifaces, err := net.Interfaces()
	if err == nil {
		var fallback string
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			lower := strings.ToLower(iface.Name)
			if strings.Contains(lower, "vethernet") || strings.Contains(lower, "wsl") ||
				strings.Contains(lower, "virtualbox") || strings.Contains(lower, "vmware") ||
				strings.Contains(lower, "docker") || strings.Contains(lower, "tailscale") {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				ip4 := ipNet.IP.To4()
				if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
					continue
				}
				s := ip4.String()
				if strings.HasPrefix(s, "192.168.") || strings.HasPrefix(s, "10.") {
					return s
				}
				if fallback == "" {
					fallback = s
				}
			}
		}
		if fallback != "" {
			return fallback
		}
	}

	// Fallback via UDP dial trick (no actual packet sent).
	conn, err := net.Dial("udp4", "8.8.8.8:80")
	if err == nil {
		defer conn.Close()
		if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
			return addr.IP.String()
		}
	}
	return "127.0.0.1"
}
