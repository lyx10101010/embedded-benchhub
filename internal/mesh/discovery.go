package mesh

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// DiscoveryPort is the UDP port hubs announce themselves on, whatever
// their web port is: a hub that does not know another's web port still
// hears it.
const DiscoveryPort = 7300

const (
	// discoveryMagic and discoveryVersion mark a discovery packet.
	discoveryMagic   = "benchhub-mesh"
	discoveryVersion = 1
	// maxDiscoveryPacket is the largest packet read; longer ones are
	// dropped.
	maxDiscoveryPacket = 512
	// nearbyTTL is how long a hub stays nearby after it was last heard.
	nearbyTTL = 90 * time.Second
	// maxNearby bounds the nearby list: anyone on the LAN can announce
	// made-up hubs.
	maxNearby = 64
	// maxNearbyPerIP bounds the entries one source IP holds, so that one
	// host announcing made-up IDs or ports cannot fill the list. Two
	// leave room for a hub that moved its web port.
	maxNearbyPerIP = 2
	// maxDiscoveredTried bounds the addresses discovery heard for one ID
	// that a link tries in one attempt, the newest.
	maxDiscoveredTried = 4
)

var (
	// announceEvery is how often this hub announces itself, ±20%. Tests
	// shorten it.
	announceEvery = 30 * time.Second
	// rebindEvery is how often a discovery port that could not be opened
	// is tried again. Tests shorten it.
	rebindEvery = 2 * time.Minute
)

// Nearby is a hub heard on the LAN. It is only a hint where a hub is:
// anyone can announce any ID, and a link to it still checks its key.
type Nearby struct {
	// ID is the ID the hub announced.
	ID string `json:"id"`
	// Name is the name it announced.
	Name string `json:"name"`
	// Address is the source IP of its announcement with the web port it
	// announced.
	Address string `json:"address"`
	// Version is its benchhub version.
	Version string `json:"version,omitempty"`
	// Seen is when it was last heard.
	Seen time.Time `json:"seen"`
}

// DiscoveryNet is how LAN discovery reaches the network. The zero value
// is the real one: a UDP socket on DiscoveryPort shared with other
// benchhubs on this machine, and announcements to 255.255.255.255 and to
// the broadcast address of each up, non-loopback IPv4 interface. Tests
// replace both, so that they never broadcast.
type DiscoveryNet struct {
	// Listen opens the socket that announcements are sent from and read
	// on; nil is the real one.
	Listen func() (net.PacketConn, error)
	// Targets are where each announcement goes, looked up for every one
	// so that interfaces may come and go; nil is the real broadcasts.
	Targets func() []net.Addr
}

// discoveryPacket is what hubs announce. The host is never in it: it is
// the packet's source address, which a hub on the same LAN cannot hide
// as easily as a field.
type discoveryPacket struct {
	Magic   string `json:"magic"`
	V       int    `json:"v"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	WebPort int    `json:"web_port"`
	Version string `json:"version"`
}

// SetWeb tells the node this hub's web port, which it presents to hubs it
// links with and announces on the LAN, and whether the web port is on
// the LAN (not loopback only). Discovery runs only then: a hub reachable
// on loopback alone has nothing to announce. Port 0 is none.
func (n *Node) SetWeb(port int, lan bool) {
	if port < 0 || port > 65535 {
		port = 0
	}
	moved := n.webPort.Swap(int64(port)) != int64(port)
	n.mu.Lock()
	n.webLAN = lan
	n.syncDiscoveryLocked()
	n.mu.Unlock()
	if moved {
		select {
		case n.announceNow <- struct{}{}:
		default:
		}
	}
}

// presentedPort is the web port this hub tells a hub it links with over a
// connection to or from host.
func (n *Node) presentedPort(host string) int {
	n.mu.Lock()
	lan := n.webLAN
	n.mu.Unlock()
	return presentPort(int(n.webPort.Load()), lan, host, n.local)
}

// presentPort is the web port port to present to a hub at host: a port
// on loopback only cannot be dialed from another machine, so only a hub
// on this one, as local tells, is given it there. 0 is none: the other
// hub then waits for this one to ask again rather than dial a port that
// does not answer.
func presentPort(port int, lan bool, host string, local func(string) bool) int {
	if lan || (host != "" && local(host)) {
		return port
	}
	return 0
}

// isLoopbackHost tells whether host names this machine's loopback.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Nearby returns the hubs heard on the LAN in the last 90 s, other than
// this one, by name. A hub heard at two addresses is listed twice.
func (n *Node) Nearby() []Nearby { return n.nearbyAt(time.Now()) }

// nearbyAt is Nearby at the time now.
func (n *Node) nearbyAt(now time.Time) []Nearby {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.pruneNearbyLocked(now)
	out := make([]Nearby, 0, len(n.nearby))
	for _, e := range n.nearby {
		if e.ID != n.self.ID {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b Nearby) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Address, b.Address))
	})
	return out
}

// pruneNearbyLocked drops the hubs not heard for nearbyTTL.
func (n *Node) pruneNearbyLocked(now time.Time) {
	n.nearby = slices.DeleteFunc(n.nearby, func(e Nearby) bool { return now.Sub(e.Seen) >= nearbyTTL })
}

// discovered returns the addresses where LAN discovery heard the hub id,
// most recently heard first. n.mu is held.
func (n *Node) discovered(id string) []string {
	now := time.Now()
	var es []Nearby
	for _, e := range n.nearby {
		if e.ID == id && now.Sub(e.Seen) < nearbyTTL {
			es = append(es, e)
		}
	}
	slices.SortStableFunc(es, func(a, b Nearby) int { return b.Seen.Compare(a.Seen) })
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Address
	}
	return out
}

// noteAnnouncement records the packet data that came from the address
// from at the time now, and reports whether it was a valid announcement
// of another hub. A hub heard at a new address wakes its link, if it has
// one that is waiting for an address.
func (n *Node) noteAnnouncement(data []byte, from net.Addr, now time.Time) bool {
	if len(data) > maxDiscoveryPacket {
		return false
	}
	var p discoveryPacket
	if err := json.Unmarshal(data, &p); err != nil {
		return false
	}
	if p.Magic != discoveryMagic || p.V != discoveryVersion || p.WebPort < 1 || p.WebPort > 65535 {
		return false
	}
	if id, err := config.ParseHubID(p.ID); err != nil || id != p.ID {
		return false
	}
	if config.CheckHubName(p.Name) != nil {
		return false
	}
	ip := sourceIP(from)
	if ip == nil {
		return false
	}
	e := Nearby{
		ID:      p.ID,
		Name:    printable(p.Name, maxRequestName),
		Address: net.JoinHostPort(ip.String(), strconv.Itoa(p.WebPort)),
		Version: printable(p.Version, maxVersionText),
		Seen:    now,
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	if p.ID == n.self.ID {
		return false
	}
	n.pruneNearbyLocked(now)
	for i := range n.nearby {
		if n.nearby[i].ID == e.ID && n.nearby[i].Address == e.Address {
			n.nearby[i] = e
			return true
		}
	}
	// A host already heard announcing this ID wakes no link: repeating
	// it, or varying its port, must not cut a link's backoff.
	newIP := true
	fromIP := 0
	for _, x := range n.nearby {
		if sameIP(x.Address, ip) {
			fromIP++
			if x.ID == e.ID {
				newIP = false
			}
		}
	}
	if fromIP >= maxNearbyPerIP {
		n.dropOldestLocked(func(x Nearby) bool { return sameIP(x.Address, ip) })
	} else if len(n.nearby) >= maxNearby {
		n.dropOldestLocked(func(Nearby) bool { return true })
	}
	n.nearby = append(n.nearby, e)
	// A link that waits for an address, or failed at the ones it had,
	// tries this one now. One whose hub answered pending or refused has
	// found it already.
	if ls := n.links[e.ID]; newIP && ls != nil && ls.sess == nil && ls.state != "pending" && ls.state != "refused" {
		wakeLocked(ls)
	}
	return true
}

// dropOldestLocked drops the nearby entry heard longest ago among those
// that match.
func (n *Node) dropOldestLocked(match func(Nearby) bool) {
	oldest := -1
	for i, x := range n.nearby {
		if match(x) && (oldest < 0 || x.Seen.Before(n.nearby[oldest].Seen)) {
			oldest = i
		}
	}
	if oldest >= 0 {
		n.nearby = slices.Delete(n.nearby, oldest, oldest+1)
	}
}

// sameIP tells whether the host of address is ip.
func sameIP(address string, ip net.IP) bool {
	host, _, err := net.SplitHostPort(address)
	return err == nil && net.ParseIP(host).Equal(ip)
}

// sourceIP is the IP a packet came from; nil when it is none a hub can be
// dialed at.
func sourceIP(from net.Addr) net.IP {
	var ip net.IP
	switch a := from.(type) {
	case *net.UDPAddr:
		ip = a.IP
	default:
		if from == nil {
			return nil
		}
		host, _, err := net.SplitHostPort(from.String())
		if err != nil {
			return nil
		}
		ip = net.ParseIP(host)
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
		return nil
	}
	return ip
}

// syncDiscoveryLocked starts or stops discovery as it should run now: on
// a running node in a mesh, with a web port on the LAN, and
// mesh.discovery not off. What was heard is forgotten when it stops.
func (n *Node) syncDiscoveryLocked() {
	want := n.running && !n.closed && n.key != nil && n.self.Name != "" &&
		n.discoveryOn && n.webLAN && n.webPort.Load() > 0
	switch {
	case want && n.stopDiscovery == nil:
		ctx, cancel := context.WithCancel(n.ctx)
		n.stopDiscovery = cancel
		n.wg.Add(1)
		go func() {
			defer n.wg.Done()
			n.runDiscovery(ctx)
		}()
	case !want && n.stopDiscovery != nil:
		n.stopDiscovery()
		n.stopDiscovery = nil
		n.nearby = nil
	}
}

// runDiscovery opens the discovery socket and serves it until ctx ends.
// A port that cannot be opened is tried again every rebindEvery, and said
// once in the activity log: the hub runs on without discovery, and links
// with an address still connect.
func (n *Node) runDiscovery(ctx context.Context) {
	listen := n.opts.Discovery.Listen
	if listen == nil {
		listen = listenDiscovery
	}
	failed := false
	for {
		pc, err := listen()
		if err != nil {
			n.log.Debug("mesh: discovery port not open", "err", err)
			if !failed {
				failed = true
				n.emit("discovery", "", fmt.Sprintf("LAN discovery is off: cannot open UDP port %d: %v; benchhub tries again every few minutes, and links with an address still connect", DiscoveryPort, err))
			}
			if !sleep(ctx, rebindEvery, nil) {
				return
			}
			continue
		}
		if failed {
			failed = false
			n.emit("discovery", "", fmt.Sprintf("LAN discovery works again on UDP port %d", DiscoveryPort))
		}
		n.serveDiscovery(ctx, pc)
		// The socket broke: open it again, not at once.
		if !sleep(ctx, time.Second, nil) {
			return
		}
	}
}

// serveDiscovery announces this hub on pc, and reads the announcements of
// others, until ctx ends or pc breaks. It closes pc.
func (n *Node) serveDiscovery(ctx context.Context, pc net.PacketConn) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	read := make(chan struct{})
	go func() {
		defer close(read)
		defer cancel()
		n.readAnnouncements(ctx, pc)
	}()
	defer func() {
		pc.Close()
		<-read
	}()
	sendFailed := false
	for {
		if err := n.announce(pc); err != nil && !sendFailed {
			sendFailed = true
			n.emit("discovery", "", "LAN discovery cannot announce this hub: "+err.Error())
		} else if err == nil {
			sendFailed = false
		}
		if !sleep(ctx, jitter(announceEvery), n.announceNow) || ctx.Err() != nil {
			return
		}
	}
}

// jitter is d ±20%.
func jitter(d time.Duration) time.Duration {
	return time.Duration(float64(d) * (0.8 + 0.4*max(0, min(1, rnd()))))
}

// readAnnouncements reads pc until ctx ends or pc is closed.
func (n *Node) readAnnouncements(ctx context.Context, pc net.PacketConn) {
	// One byte more than a packet may have: a longer one fills it.
	buf := make([]byte, maxDiscoveryPacket+1)
	for {
		k, from, err := pc.ReadFrom(buf)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if isClosed(err) {
				return
			}
			// Windows reports a datagram longer than buf as an error;
			// so may an ICMP answer to an announcement. The socket is
			// still good.
			n.log.Debug("mesh: discovery read", "err", err)
			if !sleep(ctx, 100*time.Millisecond, nil) {
				return
			}
			continue
		}
		n.noteAnnouncement(buf[:k], from, time.Now())
	}
}

// isClosed reports whether err says the socket is closed.
func isClosed(err error) bool { return err != nil && errors.Is(err, net.ErrClosed) }

// announce sends this hub's announcement to every target. The error is
// the first one, when no target could be sent to.
func (n *Node) announce(pc net.PacketConn) error {
	n.mu.Lock()
	self := n.self
	n.mu.Unlock()
	port := int(n.webPort.Load())
	if port <= 0 || self.ID == "" {
		return nil
	}
	data, err := json.Marshal(discoveryPacket{
		Magic: discoveryMagic, V: discoveryVersion, ID: self.ID, Name: self.Name,
		WebPort: port, Version: printable(n.opts.Version, maxVersionText),
	})
	if err != nil {
		return err
	}
	targets := n.opts.Discovery.Targets
	if targets == nil {
		targets = broadcastTargets
	}
	var first error
	sent := false
	for _, to := range targets() {
		if _, err := pc.WriteTo(data, to); err != nil {
			n.log.Debug("mesh: discovery announcement not sent", "to", to, "err", err)
			first = cmp.Or(first, err)
			continue
		}
		sent = true
	}
	if sent {
		return nil
	}
	return first
}

// listenDiscovery opens the real discovery socket.
func listenDiscovery() (net.PacketConn, error) {
	return listenDiscoveryAt(fmt.Sprintf(":%d", DiscoveryPort))
}

// listenDiscoveryAt opens a UDP socket at address that may send
// broadcasts, and that other benchhubs on this machine may open too.
func listenDiscoveryAt(address string) (net.PacketConn, error) {
	lc := net.ListenConfig{Control: discoveryControl}
	return lc.ListenPacket(context.Background(), "udp4", address)
}

// broadcastTargets are 255.255.255.255 and the broadcast address of each
// up, non-loopback IPv4 interface, all on DiscoveryPort. The limited
// broadcast alone may leave by one interface only.
func broadcastTargets() []net.Addr {
	out := []net.Addr{&net.UDPAddr{IP: net.IPv4bcast, Port: DiscoveryPort}}
	seen := map[string]bool{net.IPv4bcast.String(): true}
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagBroadcast == 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if b := broadcastOf(a); b != nil && !seen[b.String()] {
				seen[b.String()] = true
				out = append(out, &net.UDPAddr{IP: b, Port: DiscoveryPort})
			}
		}
	}
	return out
}

// broadcastOf is the broadcast address of an interface address; nil for
// one that is not IPv4 or whose network has no broadcast (/31, /32).
func broadcastOf(a net.Addr) net.IP {
	ipn, ok := a.(*net.IPNet)
	if !ok {
		return nil
	}
	ip4, mask := ipn.IP.To4(), ipn.Mask
	if len(mask) == net.IPv6len {
		mask = mask[12:]
	}
	if ip4 == nil || len(mask) != net.IPv4len {
		return nil
	}
	if ones, _ := mask.Size(); ones >= 31 {
		return nil
	}
	b := make(net.IP, net.IPv4len)
	for i := range b {
		b[i] = ip4[i] | ^mask[i]
	}
	return b
}
