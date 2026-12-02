//go:build linux

// Package linux programs the kernel with policy routing and nftables.
//
// Every upstream gets its own routing table whose only route is a default
// route over that upstream's TUN. A peer is sent through an upstream by an
// "ip rule from <peer>/32 lookup <table>". An nftables table masquerades what
// leaves through an upstream, clamps TCP MSS to the route MTU, and drops any
// forwarded packet from the downstream interface unless the peer and outgoing
// upstream are authorized together. Replies require the same pair. Revoking
// access before route cleanup also blocks connected routes and stale rules.
// It also drops what clients send to the host itself, except a ping to the
// gateway, the metrics endpoint and replies to what the host opened. From
// upstream interfaces it admits only replies to host-initiated traffic and
// related control errors.
//
// Lotsman shares the host's rule and route space with other software, so it
// only touches what it can prove it created: a rule of exactly the shape it
// installs (see ours) pointing at a table in [tableBase, tableLimit) whose
// routes are all default routes over lm-up- interfaces (see ownedTable). A
// table that holds anything else is never used or cleaned. Rules and routes
// of that shape left by a crash are removed at Setup.
package linux

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/anesthetised/lotsman/internal/dataplane"
)

const (
	tableBase         = 1000 // routing tables of upstreams start here; a table id doubles as the flow mark
	tableLimit        = 1100 // upstream tables are picked from [tableBase, tableLimit)
	pinRulePriority   = 3000 // "from <peer>/32 fwmark <table> lookup <table>", flows opened before a move
	probeRulePriority = 4000 // "from <upstream addr> oif <upstream> lookup <table>", for health probes
	peerRulePriority  = 5000 // "from <peer>/32 lookup <table>"
	nftTable          = "lotsman"
	upstreamSetName   = "upstreams"
	pinMapName        = "pinmark" // upstream interface → mark stamped on new flows leaving through it
	peerSetName       = "authorized_peers"
	upstreamPrefix    = "lm-up-" // every upstream interface starts with this
)

type Dataplane struct {
	down    string
	links   map[string]netlink.Link        // configured links with their kernel indices, for safe link-down
	gateway netip.Addr                     // of the installed firewall, for Verify; invalid while none is installed
	metrics netip.AddrPort                 // of the installed firewall, for Verify
	tables  map[string]int                 // upstream interface → routing table
	alive   map[string]bool                // upstream interface → flows may stay pinned to it
	allowed map[netip.Addr]map[string]bool // authorized peer and upstream interface pairs
}

func New() *Dataplane {
	return &Dataplane{links: map[string]netlink.Link{}, tables: map[string]int{}, alive: map[string]bool{}}
}

func (d *Dataplane) Setup(down dataplane.Interface, ups []dataplane.Interface, mtu int, metrics netip.AddrPort) error {
	if err := sysctl("net/ipv4/ip_forward", "1"); err != nil {
		return err
	}
	d.down = down.Name
	if err := d.configureLink(down, mtu); err != nil {
		return err
	}
	d.tables = map[string]int{}
	d.alive = map[string]bool{}
	if err := removeLeftovers(); err != nil {
		return err
	}
	if err := d.allocateTables(ups); err != nil {
		return err
	}
	if err := d.installFirewall(down.Name, down.Addr.Addr(), ups, metrics); err != nil {
		return err
	}
	return d.configureUpstreams(ups)
}

func (d *Dataplane) SetUpstreams(ups []dataplane.Interface, mtu int) error {
	link, err := netlink.LinkByName(d.down)
	if err != nil {
		return err
	}
	if err := d.allocateTables(ups); err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, up := range ups {
		keep[up.Name] = true
	}
	for name := range d.tables {
		if !keep[name] {
			if err := d.removeUpstream(name); err != nil {
				return err
			}
		}
	}
	if err := d.setUpstreamSets(ups); err != nil {
		return err
	}
	if err := d.configureUpstreams(ups); err != nil {
		return err
	}
	// The daemon keeps advertising the previous MTU if an update fails.
	// Change the downstream MTU only once the upstream set is installed.
	if err := netlink.LinkSetMTU(link, mtu); err != nil {
		return fmt.Errorf("mtu on %s: %w", d.down, err)
	}
	return nil
}

// Reserve the marks so the firewall can protect every incoming interface
// before configureUpstreams brings even the first one up.
func (d *Dataplane) allocateTables(ups []dataplane.Interface) error {
	for _, up := range ups {
		if _, ok := d.tables[up.Name]; ok {
			continue
		}
		table, err := d.allocateTable()
		if err != nil {
			return fmt.Errorf("table for %s: %w", up.Name, err)
		}
		d.tables[up.Name] = table
	}
	return nil
}

func (d *Dataplane) configureUpstreams(ups []dataplane.Interface) error {
	for _, up := range ups {
		// Reapply even for known names: recreating a link loses its address and route.
		if err := d.configureLink(up, 0); err != nil {
			return err
		}
		if err := configureProbeRouting(up, d.tables[up.Name]); err != nil {
			return err
		}
	}
	return nil
}

func configureProbeRouting(up dataplane.Interface, table int) error {
	link, err := netlink.LinkByName(up.Name)
	if err != nil {
		return err
	}
	if err := addDefaultRoute(link.Attrs().Index, table); err != nil {
		return fmt.Errorf("default route for %s in table %d: %w", up.Name, table, err)
	}
	r := netlink.NewRule()
	r.Family, r.Src = netlink.FAMILY_V4, hostNet(up.Addr.Addr())
	r.Table, r.Priority, r.OifName = table, probeRulePriority, up.Name
	if err := netlink.RuleAdd(r); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("probe rule for %s: %w", up.Name, err)
	}
	return nil
}

// addDefaultRoute adds the table's only route. It never replaces: an existing
// route is accepted only if it is already exactly this one.
func addDefaultRoute(linkIndex, table int) error {
	err := netlink.RouteAdd(&netlink.Route{
		LinkIndex: linkIndex,
		Table:     table,
		Dst:       &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)},
		Scope:     netlink.SCOPE_LINK,
	})
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	routes, listErr := rangeRoutes(table)
	if listErr != nil {
		return listErr
	}
	if len(routes) == 1 && routes[0].LinkIndex == linkIndex && isDefault(routes[0]) {
		return nil
	}
	return fmt.Errorf("table already holds a different route: %w", err)
}

func (d *Dataplane) removeUpstream(name string) error {
	table := d.tables[name]
	rules, err := d.ownRules()
	if err != nil {
		return err
	}
	if err := d.disableLink(name, netlink.LinkSetDown); err != nil {
		return err
	}
	if err := d.revokeExit(name, nil); err != nil {
		return err
	}
	for _, r := range rules {
		if r.Table == table {
			if err := netlink.RuleDel(&r); err != nil {
				return fmt.Errorf("delete rule for %s: %w", name, err)
			}
		}
	}
	if err := flushTable(table); err != nil {
		return err
	}
	// Forgotten only once clean, so a failed removal is retried by the next reload.
	delete(d.links, name)
	delete(d.tables, name)
	delete(d.alive, name)
	return nil
}

// allocateTable returns the lowest table id in range that no one uses: it has
// no route and no rule of any kind, so nothing foreign is ever adopted. Ids
// stay stable for upstreams that remain across a reload.
func (d *Dataplane) allocateTable() (int, error) {
	routes, err := rangeRoutes(0)
	if err != nil {
		return 0, err
	}
	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		return 0, err
	}
	for t := tableBase; t < tableLimit; t++ {
		if interfaceOfTable(d.tables, t) == "" && !tableBusy(t, routes, rules) {
			return t, nil
		}
	}
	return 0, fmt.Errorf("no free routing table in %d-%d: all hold other routes or rules", tableBase, tableLimit-1)
}

// tableBusy reports whether any route or rule refers to the table.
func tableBusy(table int, routes []netlink.Route, rules []netlink.Rule) bool {
	for _, r := range routes {
		if r.Table == table {
			return true
		}
	}
	for _, r := range rules {
		if r.Table == table {
			return true
		}
	}
	return false
}

// rangeRoutes lists IPv4 routes of the tables in [tableBase, tableLimit), or
// only of one table when it is nonzero.
func rangeRoutes(table int) ([]netlink.Route, error) {
	var out []netlink.Route
	err := netlink.RouteListFilteredIter(netlink.FAMILY_V4, &netlink.Route{}, netlink.RT_FILTER_TABLE, func(r netlink.Route) bool {
		if r.Table >= tableBase && r.Table < tableLimit && (table == 0 || r.Table == table) {
			out = append(out, r)
		}
		return true
	})
	return out, err
}

func linkNames() (map[int]string, error) {
	links, err := netlink.LinkList()
	if err != nil {
		return nil, err
	}
	names := make(map[int]string, len(links))
	for _, l := range links {
		names[l.Attrs().Index] = l.Attrs().Name
	}
	return names, nil
}

func isDefault(r netlink.Route) bool {
	if r.Dst == nil {
		return true
	}
	ones, _ := r.Dst.Mask.Size()
	return ones == 0
}

// ourRoute reports whether r has the shape of the route addDefaultRoute installs:
// a default route with no gateway over an lm-up- interface.
func ourRoute(r netlink.Route, names map[int]string) bool {
	return isDefault(r) && len(r.Gw) == 0 && strings.HasPrefix(names[r.LinkIndex], upstreamPrefix)
}

// ownedTable reports whether table is one Lotsman may clean: in range, and
// every route in it is ours (an empty table qualifies, e.g. after a crash took
// the interface and with it the route).
func ownedTable(table int, routes []netlink.Route, names map[int]string) bool {
	if table < tableBase || table >= tableLimit {
		return false
	}
	for _, r := range routes {
		if r.Table == table && !ourRoute(r, names) {
			return false
		}
	}
	return true
}

// ours reports whether r has exactly the shape of a rule Lotsman installs, in a
// table of its range. Any extra selector (iif, dport, goto, ...) makes it foreign.
//
//	pin:   priority 3000, from <peer>/32 fwmark <table>/0xffffffff lookup <table>
//	probe: priority 4000, from <upstream addr>/32 oif lm-up-<name> lookup <table>
//
// Legacy source-only probe rules are recognized for upgrade cleanup.
//
//	peer:  priority 5000, from <peer>/32 lookup <table>
func ours(r netlink.Rule) bool {
	if r.Table < tableBase || r.Table >= tableLimit || r.Src == nil {
		return false
	}
	if ones, bits := r.Src.Mask.Size(); bits != 32 || ones != 32 {
		return false
	}
	// Selectors we install: family, src, table, priority, mark/mask, oifname.
	if r.Family != netlink.FAMILY_V4 {
		return false
	}
	switch r.Priority {
	case pinRulePriority:
		if r.Mark != uint32(r.Table) || r.Mask == nil || *r.Mask != 0xffffffff || r.OifName != "" {
			return false
		}
	case probeRulePriority:
		if r.Mark != 0 || r.Mask != nil {
			return false
		}
		if r.OifName != "" && !strings.HasPrefix(r.OifName, upstreamPrefix) {
			return false
		}
	case peerRulePriority:
		if r.Mark != 0 || r.Mask != nil || r.OifName != "" {
			return false
		}
	default:
		return false
	}
	return noOtherSelectors(r)
}

// noOtherSelectors reports whether r sets none of the selectors Lotsman never
// uses. The fields are listed one by one, not compared as a whole rule, so a
// field a newer netlink adds with a non-zero default cannot make our own rules
// look foreign. The "unset" value of the int fields is whatever
// netlink.NewRule defaults them to (-1 in v1.3.1).
func noOtherSelectors(r netlink.Rule) bool {
	unset := netlink.NewRule()
	return r.Dst == nil &&
		r.IifName == "" &&
		r.Tos == 0 &&
		r.TunID == 0 &&
		r.Goto == unset.Goto &&
		r.Flow == unset.Flow &&
		r.SuppressIfgroup == unset.SuppressIfgroup &&
		r.SuppressPrefixlen == unset.SuppressPrefixlen &&
		!r.Invert &&
		r.Dport == nil &&
		r.Sport == nil &&
		r.IPProto == 0 &&
		r.UIDRange == nil &&
		r.Protocol == 0 &&
		r.Type == 0
}

// ownRules lists our rules that point at the tables this instance allocated.
func (d *Dataplane) ownRules() ([]netlink.Rule, error) {
	all, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		return nil, err
	}
	var out []netlink.Rule
	for _, r := range all {
		upstream := interfaceOfTable(d.tables, r.Table)
		if ours(r) && upstream != "" && (r.OifName == "" || r.OifName == upstream) {
			if probeDeletionAmbiguous(r, all) {
				return nil, fmt.Errorf("ambiguous probe rule in table %d: manual cleanup required", r.Table)
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// Rule deletion treats omitted selectors as wildcards. Refuse to delete a
// probe rule if that could select another rule with additional selectors.
func probeDeletionAmbiguous(r netlink.Rule, all []netlink.Rule) bool {
	if r.Priority != probeRulePriority {
		return false
	}
	for _, other := range all {
		if other.Priority == r.Priority && other.Table == r.Table && other.Family == r.Family &&
			reflect.DeepEqual(other.Src, r.Src) && (r.OifName == "" || other.OifName == r.OifName) && !reflect.DeepEqual(other, r) {
			return true
		}
	}
	return false
}

// Probe selectors must agree with the interface of every route in their table.
// Empty crash tables retain only the rule's lm-up- interface-name evidence.
func probeTableMatches(r netlink.Rule, routes []netlink.Route, names map[int]string) bool {
	if r.OifName == "" {
		return true
	}
	for _, route := range routes {
		if route.Table == r.Table && names[route.LinkIndex] != r.OifName {
			return false
		}
	}
	return true
}

// removeLeftovers deletes what an earlier run left behind: rules of our shape
// and routes in tables that pass ownedTable. Everything else stays.
func removeLeftovers() error {
	routes, err := rangeRoutes(0)
	if err != nil {
		return err
	}
	names, err := linkNames()
	if err != nil {
		return err
	}
	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		return err
	}
	var owned []netlink.Rule
	for _, r := range rules {
		if ours(r) && ownedTable(r.Table, routes, names) && probeTableMatches(r, routes, names) {
			if probeDeletionAmbiguous(r, rules) {
				return fmt.Errorf("ambiguous probe rule in table %d: manual cleanup required", r.Table)
			}
			owned = append(owned, r)
		}
	}
	for _, r := range owned {
		if err := netlink.RuleDel(&r); err != nil {
			return fmt.Errorf("delete leftover %v: %w", r, err)
		}
	}
	for _, r := range routes {
		if ownedTable(r.Table, routes, names) {
			if err := netlink.RouteDel(&r); err != nil {
				return fmt.Errorf("delete leftover route in table %d: %w", r.Table, err)
			}
		}
	}
	return nil
}

// flushTable deletes the routes of the table that are ours.
func flushTable(table int) error {
	routes, err := rangeRoutes(table)
	if err != nil {
		return err
	}
	names, err := linkNames()
	if err != nil {
		return err
	}
	for _, r := range routes {
		if ourRoute(r, names) {
			if err := netlink.RouteDel(&r); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *Dataplane) Route(peer netip.Addr, upstream string) error {
	return d.route(peer, upstream, netlink.RuleDel)
}

func (d *Dataplane) route(peer netip.Addr, upstream string, deleteRule func(*netlink.Rule) error) error {
	table, ok := d.tables[upstream]
	if !ok {
		return fmt.Errorf("unknown upstream %q", upstream)
	}
	rules, err := d.rulesFor(peer)
	if err != nil {
		return err
	}
	allowed := map[string]bool{upstream: true}
	currentInstalled := false
	var old []netlink.Rule
	for _, r := range rules {
		switch {
		case r.Priority == peerRulePriority && r.Table == table:
			currentInstalled = true
		case r.Priority == peerRulePriority:
			old = append(old, r)
		case r.Priority == pinRulePriority && r.Table == table:
			// Flows pinned to the upstream we are moving back to no longer need a pin.
			if err := deleteRule(&r); err != nil {
				return fmt.Errorf("remove pin for %s: %w", peer, err)
			}
		case r.Priority == pinRulePriority:
			if name := interfaceOfTable(d.tables, r.Table); d.alive[name] {
				allowed[name] = true
			}
		}
	}
	for _, r := range old {
		if name := interfaceOfTable(d.tables, r.Table); d.alive[name] {
			if err := addPinRule(peer, r.Table); err != nil {
				return err
			}
			allowed[name] = true
		}
	}
	if !currentInstalled {
		if err := addRule(peer, table, peerRulePriority); err != nil {
			return err
		}
	}
	for _, r := range old {
		if err := deleteRule(&r); err != nil {
			return fmt.Errorf("remove old rule for %s: %w", peer, err)
		}
	}
	return d.authorize(peer, allowed)
}

func (d *Dataplane) Unroute(peer netip.Addr) error {
	return d.unroute(peer, netlink.RuleDel)
}

func (d *Dataplane) unroute(peer netip.Addr, deleteRule func(*netlink.Rule) error) error {
	// Revoke before touching routes: even a failed cleanup must not leave a
	// peer authorized by an old policy rule or a connected route in main.
	if err := d.authorize(peer, nil); err != nil {
		return err
	}
	rules, err := d.rulesFor(peer)
	if err != nil {
		return err
	}
	for _, r := range rules {
		if err := deleteRule(&r); err != nil {
			return fmt.Errorf("remove rule for %s: %w", peer, err)
		}
	}
	return nil
}

// authorize replaces a peer's exit permissions in one firewall transaction.
// Restrict replies too: established conntrack state outlives routing rules.
func (d *Dataplane) authorize(peer netip.Addr, allowed map[string]bool) error {
	previous := d.allowed[peer]
	if maps.Equal(previous, allowed) {
		return nil
	}
	c := &nftables.Conn{}
	set := &nftables.Set{Table: &nftables.Table{Family: nftables.TableFamilyINet, Name: nftTable}, Name: peerSetName}
	excess := func(from, keep map[string]bool) []nftables.SetElement {
		var elems []nftables.SetElement
		for name := range from {
			if !keep[name] {
				elems = append(elems, nftables.SetElement{Key: append(peer.AsSlice(), ifname(name)...)})
			}
		}
		return elems
	}
	if remove := excess(previous, allowed); len(remove) != 0 {
		if err := c.SetDeleteElements(set, remove); err != nil {
			return err
		}
	}
	if add := excess(allowed, previous); len(add) != 0 {
		if err := c.SetAddElements(set, add); err != nil {
			return err
		}
	}
	if err := c.Flush(); err != nil {
		return fmt.Errorf("authorize exits for %s: %w", peer, err)
	}
	if len(allowed) == 0 {
		delete(d.allowed, peer)
	} else {
		d.allowed[peer] = allowed
	}
	return nil
}

// revokeExit removes forwarding permissions left by old pins. A down link
// may still be a peer's current assignment until the daemon reconciles it.
func (d *Dataplane) revokeExit(upstream string, keep map[netip.Addr]bool) error {
	for peer, allowed := range d.allowed {
		if allowed[upstream] && !keep[peer] {
			next := maps.Clone(allowed)
			delete(next, upstream)
			if err := d.authorize(peer, next); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *Dataplane) SetAlive(upstream string, alive bool) error {
	table, ok := d.tables[upstream]
	if !ok {
		return fmt.Errorf("unknown upstream %q", upstream)
	}
	d.alive[upstream] = alive
	if alive {
		return nil
	}
	all, err := d.ownRules()
	if err != nil {
		return err
	}
	current := map[netip.Addr]bool{}
	for _, r := range all {
		if r.Table == table && r.Priority == peerRulePriority {
			peer, _ := netip.AddrFromSlice(r.Src.IP)
			current[peer.Unmap()] = true
		}
	}
	if err := d.revokeExit(upstream, current); err != nil {
		return err
	}
	for _, r := range all {
		if r.Priority == pinRulePriority && r.Table == table {
			if err := netlink.RuleDel(&r); err != nil {
				return fmt.Errorf("remove pin to %s: %w", upstream, err)
			}
		}
	}
	return nil
}

func interfaceOfTable(tables map[string]int, table int) string {
	for name, t := range tables {
		if t == table {
			return name
		}
	}
	return ""
}

// Verify repairs what another tool can remove behind our back: the table
// with its peer set ("nft flush ruleset", a deleted table) is reinstalled and
// then admits no peer; our accepts in foreign forward chains (an iptables
// flush, such as by a ufw reload) are inserted again. Rules inside our table
// are not checked: only a hand-run nft command removes them and not the table.
func (d *Dataplane) Verify() (bool, error) {
	if !d.gateway.IsValid() {
		return false, nil // not installed, or torn down
	}
	c := &nftables.Conn{}
	_, err := c.GetSetByName(&nftables.Table{Family: nftables.TableFamilyINet, Name: nftTable}, peerSetName)
	reinstalled := errors.Is(err, unix.ENOENT)
	switch {
	case reinstalled:
		ups := make([]dataplane.Interface, 0, len(d.tables))
		for name := range d.tables {
			ups = append(ups, dataplane.Interface{Name: name}) // the sets need only the name
		}
		if err := d.installTable(c, d.down, d.gateway, ups, d.metrics); err != nil {
			return false, fmt.Errorf("reinstall nftables table: %w", err)
		}
	case err != nil:
		return false, fmt.Errorf("check nftables table: %w", err)
	default:
		if open, err := foreignChainsOpen(c); err != nil || open {
			return false, err
		}
	}
	// Both accepts are replaced, as Setup does, whichever went missing.
	err = closeForeignForwardChains(c)
	if err == nil {
		err = openForeignForwardChains(c, d.down)
	}
	if err != nil {
		// A reinstalled table is reported even so: its peers must be routed again.
		return reinstalled, err
	}
	return true, nil
}

// foreignChainsOpen reports whether every foreign forward chain still holds
// both accepts openForeignForwardChains inserted.
func foreignChainsOpen(c *nftables.Conn) (bool, error) {
	chains, err := foreignForwardChains(c)
	if err != nil {
		return false, err
	}
	for _, ch := range chains {
		rules, err := ourForeignRules(c, ch)
		if err != nil {
			return false, err
		}
		if len(rules) < 2 {
			return false, nil
		}
	}
	return true, nil
}

func (d *Dataplane) Teardown() error {
	return d.teardown(netlink.LinkSetDown)
}

func (d *Dataplane) teardown(disable func(netlink.Link) error) error {
	// Stop downstream ingress before changing any route, and keep the input
	// firewall until all configured upstream links are down as well.
	if err := d.disableLink(d.down, disable); err != nil {
		return err
	}
	// Taking an upstream down can remove its kernel routes. Check for
	// ambiguous routing ownership while the links are still up.
	rules, err := d.ownRules()
	if err != nil {
		return err
	}
	for name := range d.links {
		if name != d.down {
			if err := d.disableLink(name, disable); err != nil {
				return err
			}
		}
	}
	for _, r := range rules {
		if delErr := netlink.RuleDel(&r); delErr != nil {
			err = errors.Join(err, fmt.Errorf("delete rule %v: %w", r, delErr))
		}
	}
	for _, table := range d.tables {
		err = errors.Join(err, flushTable(table))
	}
	d.gateway = netip.Addr{} // Verify must not reinstall what is being removed
	c := &nftables.Conn{}
	err = errors.Join(err, closeForeignForwardChains(c))
	c.DelTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: nftTable})
	if flushErr := c.Flush(); flushErr != nil && !errors.Is(flushErr, unix.ENOENT) {
		err = errors.Join(err, flushErr)
	}
	if err == nil {
		clear(d.links)
	}
	return err
}

func (d *Dataplane) disableLink(name string, disable func(netlink.Link) error) error {
	if link := d.links[name]; link != nil {
		// Use the original index. The daemon may already have closed this
		// link, and another interface may now have the same name.
		if err := disable(link); err != nil && !errors.Is(err, unix.ENODEV) {
			return fmt.Errorf("disable %s: %w", name, err)
		}
	}
	return nil
}

func (d *Dataplane) configureLink(iface dataplane.Interface, mtu int) error {
	link, err := netlink.LinkByName(iface.Name)
	if err != nil {
		return fmt.Errorf("interface %s: %w", iface.Name, err)
	}
	d.links[iface.Name] = link // retain even if configuration only partly succeeds
	addr, err := netlink.ParseAddr(iface.Addr.String())
	if err != nil {
		return err
	}
	if err := netlink.AddrReplace(link, addr); err != nil {
		return fmt.Errorf("address %s on %s: %w", iface.Addr, iface.Name, err)
	}
	if mtu != 0 {
		if err := netlink.LinkSetMTU(link, mtu); err != nil {
			return fmt.Errorf("mtu on %s: %w", iface.Name, err)
		}
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("up %s: %w", iface.Name, err)
	}
	// Replies from the internet arrive on an upstream TUN while the main table
	// would route their source via the host uplink; strict reverse-path
	// filtering would drop them. Loose mode accepts any reachable source.
	return sysctl("net/ipv4/conf/"+iface.Name+"/rp_filter", "2")
}

func addRule(src netip.Addr, table, priority int) error {
	r := netlink.NewRule()
	r.Family = netlink.FAMILY_V4
	r.Src = hostNet(src)
	r.Table = table
	r.Priority = priority
	if err := netlink.RuleAdd(r); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("rule from %s lookup %d: %w", src, table, err)
	}
	return nil
}

// addPinRule keeps flows the peer opened through table's upstream on it:
// "from <peer> fwmark <table> lookup <table>", ahead of the peer's plain rule.
func addPinRule(peer netip.Addr, table int) error {
	r := netlink.NewRule()
	r.Family = netlink.FAMILY_V4
	r.Src = hostNet(peer)
	r.Mark = uint32(table)
	mask := uint32(0xffffffff)
	r.Mask = &mask
	r.Table = table
	r.Priority = pinRulePriority
	if err := netlink.RuleAdd(r); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("pin rule from %s fwmark %d: %w", peer, table, err)
	}
	return nil
}

// rulesFor lists the peer's plain and pin rules.
func (d *Dataplane) rulesFor(peer netip.Addr) ([]netlink.Rule, error) {
	all, err := d.ownRules()
	if err != nil {
		return nil, err
	}
	var out []netlink.Rule
	for _, r := range all {
		if (r.Priority == peerRulePriority || r.Priority == pinRulePriority) && r.Src.IP.Equal(peer.AsSlice()) {
			out = append(out, r)
		}
	}
	return out, nil
}

func hostNet(a netip.Addr) *net.IPNet {
	return &net.IPNet{IP: a.AsSlice(), Mask: net.CIDRMask(a.BitLen(), a.BitLen())}
}

// sysctl sets a kernel parameter unless it already has that value, so a
// container with a read-only /proc/sys still works when the operator presets it.
func sysctl(key, value string) error {
	path := filepath.Join("/proc/sys", key)
	if current, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(current)) == value {
		return nil
	}
	if err := os.WriteFile(path, []byte(value), 0); err != nil {
		return fmt.Errorf("sysctl %s=%s: %w", key, value, err)
	}
	return nil
}

func (d *Dataplane) installFirewall(down string, gateway netip.Addr, ups []dataplane.Interface, metrics netip.AddrPort) error {
	c := &nftables.Conn{}
	if err := closeForeignForwardChains(c); err != nil {
		return err
	}
	if err := d.installTable(c, down, gateway, ups, metrics); err != nil {
		return err
	}
	return openForeignForwardChains(c, down)
}

// installTable replaces our table. The new one admits no peer.
func (d *Dataplane) installTable(c *nftables.Conn, down string, gateway netip.Addr, ups []dataplane.Interface, metrics netip.AddrPort) error {
	// Replace in one transaction so an existing input chain stays effective
	// until its replacement is ready. The initial AddTable also covers an absent table.
	table := &nftables.Table{Family: nftables.TableFamilyINet, Name: nftTable}
	c.AddTable(table)
	c.DelTable(table)
	c.AddTable(table)
	peers := &nftables.Set{Table: table, Name: peerSetName, Concatenation: true,
		KeyType: nftables.MustConcatSetType(nftables.TypeIPAddr, nftables.TypeIFName)}
	if err := c.AddSet(peers, nil); err != nil {
		return err
	}
	upSet := &nftables.Set{Table: table, Name: upstreamSetName, KeyType: nftables.TypeIFName, KeyByteOrder: binaryutil.NativeEndian}
	if err := c.AddSet(upSet, d.upstreamElements(ups)); err != nil {
		return err
	}
	pinMap := &nftables.Set{Table: table, Name: pinMapName, IsMap: true,
		KeyType: nftables.TypeIFName, KeyByteOrder: binaryutil.NativeEndian, DataType: nftables.TypeMark}
	if err := c.AddSet(pinMap, d.pinElements(ups)); err != nil {
		return err
	}

	accept := nftables.ChainPolicyAccept
	forward := c.AddChain(&nftables.Chain{
		Name: "forward", Table: table, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookForward, Priority: nftables.ChainPriorityFilter, Policy: &accept,
	})
	// Clients reach the host itself only for ping to the gateway and the
	// metrics endpoint. Our drop is final: no other firewall can reopen it.
	input := c.AddChain(&nftables.Chain{
		Name: "input", Table: table, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookInput, Priority: nftables.ChainPriorityFilter, Policy: &accept,
	})
	postrouting := c.AddChain(&nftables.Chain{
		Name: "postrouting", Table: table, Type: nftables.ChainTypeNAT,
		Hooknum: nftables.ChainHookPostrouting, Priority: nftables.ChainPriorityNATSource, Policy: &accept,
	})
	// Flow pinning: a new flow is stamped with the table it first left
	// through; later packets carry that mark into routing, where a pin rule
	// may send them back to the same upstream after the peer has moved.
	restore := c.AddChain(&nftables.Chain{
		Name: "restore_mark", Table: table, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookPrerouting, Priority: nftables.ChainPriorityMangle, Policy: &accept,
	})
	stamp := c.AddChain(&nftables.Chain{
		Name: "stamp_mark", Table: table, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookPostrouting, Priority: nftables.ChainPriorityMangle, Policy: &accept,
	})

	iifIs := func(name string) []expr.Any {
		return []expr.Any{
			&expr.Meta{Key: expr.MetaKeyIIFNAME, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: ifname(name)},
		}
	}
	iifInUps := []expr.Any{
		&expr.Meta{Key: expr.MetaKeyIIFNAME, Register: 1},
		&expr.Lookup{SourceRegister: 1, SetName: upSet.Name, SetID: upSet.ID},
	}
	oifIs := func(name string) []expr.Any {
		return []expr.Any{
			&expr.Meta{Key: expr.MetaKeyOIFNAME, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: ifname(name)},
		}
	}
	oifInUps := []expr.Any{
		&expr.Meta{Key: expr.MetaKeyOIFNAME, Register: 1},
		&expr.Lookup{SourceRegister: 1, SetName: upSet.Name, SetID: upSet.ID},
	}
	rule := func(chain *nftables.Chain, parts ...[]expr.Any) {
		var exprs []expr.Any
		for _, p := range parts {
			exprs = append(exprs, p...)
		}
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: exprs})
	}

	rule(forward, iifIs(down), oifInUps, tcpSyn, clampMSS)
	peerInSet := func(offset uint32, upstream expr.MetaKey) []expr.Any {
		return []expr.Any{
			&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.NFPROTO_IPV4}},
			// The IPv4 address and interface name occupy adjacent registers.
			&expr.Payload{DestRegister: unix.NFT_REG32_00, Base: expr.PayloadBaseNetworkHeader, Offset: offset, Len: 4},
			&expr.Meta{Key: upstream, Register: unix.NFT_REG32_01},
			&expr.Lookup{SourceRegister: unix.NFT_REG32_00, SetName: peers.Name, SetID: peers.ID},
		}
	}
	rule(forward, iifIs(down), oifInUps, peerInSet(12, expr.MetaKeyOIFNAME), accepting)                // IPv4 source
	rule(forward, iifInUps, oifIs(down), peerInSet(16, expr.MetaKeyIIFNAME), ctEstablished, accepting) // IPv4 destination
	rule(forward, iifIs(down), dropping)
	rule(forward, iifInUps, dropping)
	// A first packet from a client is dropped before conntrack confirms it, so
	// established/related only admits replies to what the host opened toward
	// clients, ICMP errors included. Cryptokey routing pins each client's source.
	rule(input, iifIs(down), ctEstablished, accepting)
	rule(input, iifIs(down), daddrIs(gateway), icmpEchoRequest, accepting)
	if a := metrics.Addr().Unmap(); a.Is4() && !a.IsLoopback() {
		rule(input, iifIs(down), daddrIs(a), tcpDport(metrics.Port()), accepting)
	}
	rule(input, iifIs(down), dropping)
	// Accept replies to gateway traffic, including probe responses and related
	// ICMP errors. An original-direction packet cannot use an established host
	// listener connection as an exception.
	rule(input, iifInUps, ctEstablished, []expr.Any{
		&expr.Ct{Key: expr.CtKeyDIRECTION, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{1}}, // ct direction reply
	}, accepting)
	rule(input, iifInUps, dropping)
	rule(postrouting, oifInUps, []expr.Any{&expr.Masq{}})
	// iifname lm0 ct mark != 0 meta mark set ct mark
	rule(restore, iifIs(down), []expr.Any{
		&expr.Ct{Key: expr.CtKeyMARK, Register: 1},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{0, 0, 0, 0}},
		&expr.Meta{Key: expr.MetaKeyMARK, Register: 1, SourceRegister: true},
	})
	// iifname lm0 ct mark 0 ct mark set oifname map @pinmark
	rule(stamp, iifIs(down), []expr.Any{
		&expr.Ct{Key: expr.CtKeyMARK, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{0, 0, 0, 0}},
		&expr.Meta{Key: expr.MetaKeyOIFNAME, Register: 1},
		&expr.Lookup{SourceRegister: 1, DestRegister: 1, IsDestRegSet: true, SetName: pinMap.Name, SetID: pinMap.ID},
		&expr.Ct{Key: expr.CtKeyMARK, Register: 1, SourceRegister: true},
	})

	if err := c.Flush(); err != nil {
		return fmt.Errorf("install nftables rules: %w", err)
	}
	d.allowed = map[netip.Addr]map[string]bool{}
	d.gateway, d.metrics = gateway, metrics
	return nil
}

// setUpstreamSets replaces the members of the "upstreams" set and the
// "pinmark" map in one transaction; the rules referencing them are untouched.
func (d *Dataplane) setUpstreamSets(ups []dataplane.Interface) error {
	c := &nftables.Conn{}
	table := &nftables.Table{Family: nftables.TableFamilyINet, Name: nftTable}
	set, err := c.GetSetByName(table, upstreamSetName)
	if err != nil {
		return fmt.Errorf("upstreams set: %w", err)
	}
	pins, err := c.GetSetByName(table, pinMapName)
	if err != nil {
		return fmt.Errorf("pinmark map: %w", err)
	}
	c.FlushSet(set)
	c.FlushSet(pins)
	if len(ups) > 0 {
		if err := c.SetAddElements(set, d.upstreamElements(ups)); err != nil {
			return err
		}
		if err := c.SetAddElements(pins, d.pinElements(ups)); err != nil {
			return err
		}
	}
	if err := c.Flush(); err != nil {
		return fmt.Errorf("update upstream sets: %w", err)
	}
	return nil
}

func (d *Dataplane) upstreamElements(ups []dataplane.Interface) []nftables.SetElement {
	var elems []nftables.SetElement
	for _, up := range ups {
		elems = append(elems, nftables.SetElement{Key: ifname(up.Name)})
	}
	return elems
}

func (d *Dataplane) pinElements(ups []dataplane.Interface) []nftables.SetElement {
	var elems []nftables.SetElement
	for _, up := range ups {
		elems = append(elems, nftables.SetElement{Key: ifname(up.Name), Val: binaryutil.NativeEndian.PutUint32(uint32(d.tables[up.Name]))})
	}
	return elems
}

// foreignRuleComment marks the rules Lotsman inserts into chains it does not own.
const foreignRuleComment = "lotsman"

// openForeignForwardChains inserts accept rules at the top of every other
// forward base chain. Docker sets "iptables -P FORWARD DROP" and ufw adds
// its own drops; a drop in any chain on the hook wins over our accept, so the
// forwarded traffic must be accepted there too. Interface names are matched
// by prefix because sets cannot be shared across tables.
func openForeignForwardChains(c *nftables.Conn, down string) error {
	chains, err := foreignForwardChains(c)
	if err != nil {
		return err
	}
	comment := userdata.AppendString(nil, userdata.TypeComment, foreignRuleComment)
	for _, ch := range chains {
		oifUp := []expr.Any{
			&expr.Meta{Key: expr.MetaKeyOIFNAME, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte(upstreamPrefix)},
		}
		iifUp := []expr.Any{
			&expr.Meta{Key: expr.MetaKeyIIFNAME, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte(upstreamPrefix)},
		}
		iifDown := []expr.Any{
			&expr.Meta{Key: expr.MetaKeyIIFNAME, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: ifname(down)},
		}
		oifDown := []expr.Any{
			&expr.Meta{Key: expr.MetaKeyOIFNAME, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: ifname(down)},
		}
		// Insert in reverse so the final order is: downstream→upstream, then replies.
		c.InsertRule(&nftables.Rule{Table: ch.Table, Chain: ch, UserData: comment,
			Exprs: concat(iifUp, oifDown, ctEstablished, accepting)})
		c.InsertRule(&nftables.Rule{Table: ch.Table, Chain: ch, UserData: comment,
			Exprs: concat(iifDown, oifUp, accepting)})
	}
	if err := c.Flush(); err != nil {
		return fmt.Errorf("open foreign forward chains: %w", err)
	}
	return nil
}

func closeForeignForwardChains(c *nftables.Conn) error {
	chains, err := foreignForwardChains(c)
	if err != nil {
		return err
	}
	for _, ch := range chains {
		rules, err := ourForeignRules(c, ch)
		if err != nil {
			return err
		}
		for _, r := range rules {
			if err := c.DelRule(r); err != nil {
				return err
			}
		}
	}
	return c.Flush()
}

// ourForeignRules lists the rules openForeignForwardChains inserted into ch.
func ourForeignRules(c *nftables.Conn, ch *nftables.Chain) ([]*nftables.Rule, error) {
	rules, err := c.GetRules(ch.Table, ch)
	if err != nil {
		return nil, err
	}
	var out []*nftables.Rule
	for _, r := range rules {
		if isForeignAccept(r) {
			out = append(out, r)
		}
	}
	return out, nil
}

// isForeignAccept reports whether openForeignForwardChains inserted r.
func isForeignAccept(r *nftables.Rule) bool {
	comment, ok := userdata.GetString(r.UserData, userdata.TypeComment)
	return ok && comment == foreignRuleComment
}

// foreignForwardChains lists IPv4-capable base chains on the forward hook that Lotsman does not own.
func foreignForwardChains(c *nftables.Conn) ([]*nftables.Chain, error) {
	all, err := c.ListChains()
	if err != nil {
		return nil, fmt.Errorf("list nftables chains: %w", err)
	}
	var out []*nftables.Chain
	for _, ch := range all {
		if isForeignForwardChain(ch) {
			out = append(out, ch)
		}
	}
	return out, nil
}

// isForeignForwardChain reports whether ch is an IPv4-capable base chain on
// the forward hook that Lotsman does not own.
func isForeignForwardChain(ch *nftables.Chain) bool {
	if ch == nil || ch.Table == nil || ch.Table.Name == nftTable || ch.Hooknum == nil || *ch.Hooknum != *nftables.ChainHookForward {
		return false
	}
	return ch.Table.Family == nftables.TableFamilyIPv4 || ch.Table.Family == nftables.TableFamilyINet
}

func concat(parts ...[]expr.Any) []expr.Any {
	var out []expr.Any
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

var (
	accepting = []expr.Any{&expr.Verdict{Kind: expr.VerdictAccept}}
	dropping  = []expr.Any{&expr.Verdict{Kind: expr.VerdictDrop}}

	// tcp flags syn
	tcpSyn = []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_TCP}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 13, Len: 1},
		&expr.Bitwise{DestRegister: 1, SourceRegister: 1, Len: 1, Mask: []byte{0x02}, Xor: []byte{0x00}},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{0x00}},
	}
	// tcp option maxseg size set rt mtu
	clampMSS = []expr.Any{
		&expr.Rt{Register: 1, Key: expr.RtTCPMSS},
		&expr.Byteorder{DestRegister: 1, SourceRegister: 1, Op: expr.ByteorderHton, Len: 2, Size: 2},
		&expr.Exthdr{SourceRegister: 1, Type: unix.TCPOPT_MAXSEG, Offset: 2, Len: 2, Op: expr.ExthdrOpTcpopt},
	}
	// ct state established,related
	ctEstablished = []expr.Any{
		&expr.Ct{Key: expr.CtKeySTATE, Register: 1},
		&expr.Bitwise{
			DestRegister: 1, SourceRegister: 1, Len: 4,
			Mask: binaryutil.NativeEndian.PutUint32(expr.CtStateBitESTABLISHED | expr.CtStateBitRELATED),
			Xor:  binaryutil.NativeEndian.PutUint32(0),
		},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{0, 0, 0, 0}},
	}
	// icmp type echo-request
	icmpEchoRequest = []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_ICMP}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 0, Len: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{8}},
	}
)

// daddrIs matches "ip daddr <a>" for an IPv4 address.
func daddrIs(a netip.Addr) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.NFPROTO_IPV4}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: a.AsSlice()},
	}
}

// tcpDport matches "tcp dport <port>".
func tcpDport(port uint16) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_TCP}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.BigEndian.PutUint16(port)},
	}
}

// ifname is an interface name as nftables stores it: zero-padded to IFNAMSIZ.
func ifname(n string) []byte {
	b := make([]byte, unix.IFNAMSIZ)
	copy(b, n)
	return b
}
