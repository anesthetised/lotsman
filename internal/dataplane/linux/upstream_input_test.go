//go:build linux && integration

package linux

import (
	"errors"
	"net"
	"net/netip"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/anesthetised/lotsman/internal/dataplane"
)

// A veth and a provider namespace stand in for the upstream TUN. Exercise
// the input hook independently of the provider protocol and host firewall.
func TestUpstreamHostInput(t *testing.T) {
	for _, phase := range []string{"setup", "partial setup", "partial reload", "repair"} {
		t.Run(phase, func(t *testing.T) {
			packetLinks(t)
			d := New()
			t.Cleanup(func() {
				if err := d.Teardown(); err != nil {
					t.Error(err)
				}
			})
			down := dataplane.Interface{Name: "lm0", Addr: netip.MustParsePrefix("10.77.0.1/24")}
			ups := []dataplane.Interface{{Name: "lm-up-a", Addr: netip.MustParsePrefix("10.8.0.2/24")}}
			missing := dataplane.Interface{Name: "lm-up-missing", Addr: netip.MustParsePrefix("10.9.0.2/24")}
			switch phase {
			case "partial setup":
				if err := d.Setup(down, append(ups, missing), 1380, packetMetrics); err == nil {
					t.Fatal("expected missing link error")
				}
			case "partial reload":
				if err := d.Setup(down, nil, 1380, packetMetrics); err != nil {
					t.Fatal(err)
				}
				if err := d.SetUpstreams(append(ups, missing), 1280); err == nil {
					t.Fatal("expected missing link error")
				}
				link, err := net.InterfaceByName(down.Name)
				if err != nil {
					t.Fatal(err)
				}
				if link.MTU != 1380 {
					t.Errorf("MTU after failed reload = %d, want the previous 1380", link.MTU)
				}
			default:
				if err := d.Setup(down, ups, 1380, packetMetrics); err != nil {
					t.Fatal(err)
				}
				if phase == "repair" {
					packetCommand(t, "nft", "delete", "table", "inet", nftTable)
					if repaired, err := d.Verify(); !repaired || err != nil {
						t.Fatalf("firewall repair = %v, %v", repaired, err)
					}
				}
			}
			// A client-only exception is still host-local traffic on the provider link.
			packetCommand(t, "ip", "-n", "lm-provider", "route", "add", "10.77.0.0/24", "via", "10.8.0.2")
			ln, err := net.Listen("tcp4", packetMetrics.String())
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			connect := func(ns string) error {
				return exec.Command("ip", "netns", "exec", ns, "timeout", "1", "bash", "-c", "echo x >/dev/tcp/10.77.0.1/9100").Run()
			}
			if err := connect("lm-client"); err != nil {
				t.Fatalf("metrics listener unavailable to downstream client: %v", err)
			}
			var timeout *exec.ExitError
			if err := connect("lm-provider"); !errors.As(err, &timeout) || timeout.ExitCode() != 124 {
				t.Errorf("upstream connection to metrics = %v, want dropped packets (timeout)", err)
			}
			// The gateway can initiate an exchange and receive the echo reply.
			packetCommand(t, "ping", "-n", "-c", "1", "-W", "1", "-I", "lm-up-a", "10.8.0.1")
			// An ICMP port-unreachable for a gateway datagram is related traffic.
			c, err := net.Dial("udp4", "10.8.0.1:19000")
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write([]byte("probe")); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Read(make([]byte, 1)); !errors.Is(err, unix.ECONNREFUSED) {
				t.Errorf("gateway did not receive related ICMP port-unreachable: %v", err)
			}
			if err := d.Teardown(); err != nil {
				t.Fatal(err)
			}
			link, err := net.InterfaceByName("lm-up-a")
			if err != nil {
				t.Fatal(err)
			}
			if link.Flags&net.FlagUp != 0 {
				t.Error("upstream still up after input protection removed")
			}
		})
	}
}

// Reload normally closes removed TUNs before asking the dataplane to remove
// their rules. A new kernel link with the same name belongs to its creator.
func TestRemoveClosedUpstreamPreservesReusedName(t *testing.T) {
	for _, name := range []string{"lm0", "lm-up-a"} {
		dummy(t, name)
	}
	d := New()
	t.Cleanup(func() {
		if err := d.Teardown(); err != nil {
			t.Error(err)
		}
	})
	down := dataplane.Interface{Name: "lm0", Addr: netip.MustParsePrefix("10.77.0.1/24")}
	ups := []dataplane.Interface{{Name: "lm-up-a", Addr: netip.MustParsePrefix("10.8.0.2/24")}}
	if err := d.Setup(down, ups, 1380, packetMetrics); err != nil {
		t.Fatal(err)
	}
	packetCommand(t, "ip", "link", "del", "lm-up-a")
	dummy(t, "lm-up-a")
	packetCommand(t, "ip", "link", "set", "lm-up-a", "up")
	if err := d.SetUpstreams(nil, 1380); err != nil {
		t.Fatal(err)
	}
	link, err := net.InterfaceByName("lm-up-a")
	if err != nil {
		t.Fatal(err)
	}
	if link.Flags&net.FlagUp == 0 {
		t.Error("removing the old upstream disabled its name's new owner")
	}
}
