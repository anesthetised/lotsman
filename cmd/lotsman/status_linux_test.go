package main

import (
	"net/netip"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/anesthetised/lotsman/internal/daemon"
)

func TestWriteStatusPrivate(t *testing.T) {
	want := statusFile{
		UpdatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		ClientMTU: 1280,
		Upstreams: []daemon.UpstreamStatus{{Name: "test-exit", Routed: 1}},
		Peers: []daemon.PeerStatus{{
			ID:       1,
			User:     "test-user",
			Device:   "test-device",
			Address:  netip.MustParseAddr("192.0.2.2"),
			Upstream: "test-exit",
		}},
	}
	for _, test := range []struct {
		name    string
		replace bool
	}{
		{name: "new"},
		{name: "replace legacy files", replace: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			stateDir := t.TempDir()
			if err := os.Chmod(stateDir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := statusPath(stateDir)
			if test.replace {
				for _, legacy := range []string{path, path + ".tmp"} {
					if err := os.WriteFile(legacy, []byte("{}"), 0o644); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(legacy, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := writeStatus(stateDir, want); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != 0o600 {
				t.Errorf("status mode = %#o, want 0600", got)
			}
			if _, err := os.Lstat(path + ".tmp"); !os.IsNotExist(err) {
				t.Errorf("legacy temporary file was not removed: %v", err)
			}
			got, err := readStatus(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("readStatus = %+v, want %+v", got, want)
			}
		})
	}
}
