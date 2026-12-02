package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anesthetised/lotsman/internal/awgconf"
)

func TestClientMTUUsesInterfaceAndOuterLimitsAtStartupAndReload(t *testing.T) {
	h := newHarness(t)
	path := filepath.Join(h.dir, "nl.conf")
	provider := strings.NewReplacer("MTU = 1400\n", "MTU = 1280\n", "S4 = 8\n", "S4 = 20\n").Replace(mustRead(t, path))
	if err := os.WriteFile(path, []byte(provider), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.d.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.d.stop)
	if client := h.d.ClientMTU(); client != 1280 || h.dp.MTU != 1280 {
		t.Fatalf("client MTU / dataplane MTU at startup = %d / %d, want 1280", client, h.dp.MTU)
	}
	padded := strings.Replace(provider, "S4 = 20\n", "S4 = 20\nContentPaddingAddition = 0-160\n", 1)
	if err := os.WriteFile(path, []byte(padded), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.d.Reload(context.Background(), h.cfg); err != nil {
		t.Fatal(err)
	}
	if client := h.d.ClientMTU(); client != 1240 || h.dp.MTU != 1240 { // 1500 - 80 - 20 - 160
		t.Errorf("client MTU / dataplane MTU after reload = %d / %d, want 1240", client, h.dp.MTU)
	}
}

// Reload closes a replaced link after publishing the surviving links and
// before opening its replacement. Check what callers see in that window.
type checkMTUOnClose struct {
	link
	check func()
}

func (l checkMTUOnClose) Close() {
	defer l.link.Close()
	l.check()
}

func TestAdvertisedMTUDuringReload(t *testing.T) {
	h := newRetryHarness(t)
	checked := false
	nl := h.d.ups[0]
	nl.link = checkMTUOnClose{nl.link, func() {
		checked = true
		checkAdvertisedMTU(t, h, 1400)
	}}
	providerConf(t, h.dir, "nl", "10.8.0.2/32", 1280)
	// The replacement can be applied even though another provider is missing.
	if err := os.Remove(filepath.Join(h.dir, "fr.conf")); err != nil {
		t.Fatal(err)
	}
	if err := h.d.Reload(t.Context(), h.withFR); err == nil || !strings.Contains(err.Error(), "upstream fr") {
		t.Fatalf("Reload error = %v, want the missing fr provider", err)
	}
	if !checked {
		t.Fatal("nl was not replaced")
	}
	checkAdvertisedMTU(t, h, 1280)
}

func TestAdvertisedMTUAfterDataplaneFailure(t *testing.T) {
	h := newRetryHarness(t)
	h.d.dp = &failingSetUpstreams{Dataplane: h.dp, failures: 1}
	providerConf(t, h.dir, "nl", "10.8.0.2/32", 1280)
	if err := h.d.Reload(t.Context(), h.cfg); err == nil || !strings.Contains(err.Error(), "dataplane") {
		t.Fatalf("Reload error = %v, want the injected dataplane failure", err)
	}
	checkAdvertisedMTU(t, h, 1400)
	h.round(t)
	checkAdvertisedMTU(t, h, 1280)
}

func checkAdvertisedMTU(t *testing.T, h *retryHarness, want int) {
	t.Helper()
	client, err := awgconf.Parse(strings.NewReader(h.d.PeerConfig(h.peer)))
	if err != nil {
		t.Fatal(err)
	}
	gauge, ok := metric(h.d.Metrics(), "lotsman_client_mtu")
	if got := h.d.ClientMTU(); got != want || client.Interface.MTU != want || !ok || gauge != float64(want) || h.dp.MTU != want {
		t.Errorf("MTU status/config/gauge/dataplane = %d/%d/%v/%d, want %d", got, client.Interface.MTU, gauge, h.dp.MTU, want)
	}
}
