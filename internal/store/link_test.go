package store

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/anesthetised/lotsman/internal/policy"
)

func TestLinks(t *testing.T) {
	s := open(t)
	if _, err := s.IssueLink("alice"); !errors.Is(err, ErrNotFound) {
		t.Errorf("link for a missing user: %v", err)
	}
	s.CreateUser("alice")
	s.CreateUser("bob")

	first, err := s.IssueLink("alice")
	if err != nil {
		t.Fatal(err)
	}
	if !ValidToken(first) {
		t.Errorf("token %q is not of the issued form", first)
	}
	if user, err := s.ResolveLink(first); err != nil || user != "alice" {
		t.Errorf("resolve = %q, %v", user, err)
	}
	if u, err := s.User("alice"); err != nil || !u.HasLink {
		t.Errorf("alice after issue: %+v, %v", u, err)
	}
	if u, err := s.User("bob"); err != nil || u.HasLink {
		t.Errorf("bob without a link: %+v, %v", u, err)
	}

	// Rotation: the old token dies with the new one's birth.
	second, err := s.IssueLink("alice")
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatal("rotation returned the same token")
	}
	if _, err := s.ResolveLink(first); !errors.Is(err, ErrNotFound) {
		t.Errorf("rotated token still resolves: %v", err)
	}
	if user, err := s.ResolveLink(second); err != nil || user != "alice" {
		t.Errorf("new token: %q, %v", user, err)
	}

	bobs, err := s.IssueLink("bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeLink("alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveLink(second); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoked token still resolves: %v", err)
	}
	if u, _ := s.User("alice"); u.HasLink {
		t.Error("alice still has a link after revoke")
	}
	if err := s.RevokeLink("alice"); err != nil {
		t.Errorf("revoking twice: %v", err)
	}
	if err := s.RevokeLink("carol"); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoke for a missing user: %v", err)
	}
	if user, err := s.ResolveLink(bobs); err != nil || user != "bob" {
		t.Errorf("another user's revoke touched bob's link: %q, %v", user, err)
	}

	// A removed user's link dies with them, and the name reused later
	// does not inherit it.
	if err := s.DeleteUser("bob"); err != nil {
		t.Fatal(err)
	}
	s.CreateUser("bob")
	if _, err := s.ResolveLink(bobs); !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed user's token resolves: %v", err)
	}

	for _, bad := range []string{"", "x", strings.Repeat("A", TokenLen-1), strings.Repeat("A", TokenLen+1),
		strings.Repeat("+", TokenLen), strings.Repeat("A", TokenLen-1) + "="} {
		if _, err := s.ResolveLink(bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("resolve %q: %v", bad, err)
		}
	}
}

// Only a token's hash is stored: neither the database nor its WAL holds
// the token, in any encoding a reader of the files might try.
func TestLinkTokenIsNotStored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lotsman.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.CreateUser("alice")
	token, err := s.IssueLink("alice")
	if err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err := s.db.QueryRow(`SELECT token_hash FROM user_links`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, hashToken(token)) || len(stored) != 32 {
		t.Errorf("stored %x, want the token's SHA-256", stored)
	}
	for _, f := range []string{path, path + "-wal"} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(token)) {
			t.Errorf("%s holds the token", filepath.Base(f))
		}
	}
}

// A database as the history release left it (schema 5) gains user links and
// keeps its history.
func TestMigrateFromVersion5(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lotsman.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:5] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`PRAGMA user_version = 5;
		INSERT INTO users (id, name, created_at) VALUES (1, 'alice', '2026-11-01T00:00:00Z');
		INSERT INTO upstream_samples VALUES ('nl', 1763985600, 1, 20, 1000, 100);`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	s.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	if version != len(migrations) {
		t.Errorf("user_version = %d, want %d", version, len(migrations))
	}
	token, err := s.IssueLink("alice")
	if err != nil {
		t.Fatal(err)
	}
	if user, err := s.ResolveLink(token); err != nil || user != "alice" {
		t.Errorf("ResolveLink after migration = %q, %v", user, err)
	}
	if n := countRows(t, s, "upstream_samples"); n != 1 {
		t.Errorf("upstream_samples after migration: %d rows, want 1", n)
	}
	backups, _ := filepath.Glob(path + ".v5-*.bak")
	if len(backups) != 1 {
		t.Errorf("backups = %v", backups)
	}
}

// An active link from an existing database resolves after restart. Its
// generation survives link rotation and disappears with the account.
func TestLinkAccountLifetime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lotsman.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	owned, err := s.AddUserPeer("alice", "phone", policy.DefaultRoute(), subnet)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.IssueLink("alice")
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.ResolveAccount(first)
	if err != nil || before.Generation == "" {
		t.Fatalf("original generation: %+v, %v", before, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if after, err := s.ResolveAccount(first); err != nil || after != before {
		t.Fatalf("existing link after restart: %+v, %v", after, err)
	}
	second, err := s.IssueLink("alice")
	if err != nil {
		t.Fatal(err)
	}
	if after, err := s.ResolveAccount(second); err != nil || after != before {
		t.Fatalf("rotated link: %+v, %v", after, err)
	}
	if _, _, err := s.AccountDevices(fmt.Sprintf("%X", hashToken(second))); !errors.Is(err, ErrNotFound) {
		t.Errorf("a later link hash was accepted as an account generation: %v", err)
	}
	_, peers, err := s.AccountDevices(before.Generation)
	if err != nil || len(peers) != 1 || peers[0].ID != owned.ID {
		t.Fatalf("account devices after rotation: count %d, err %v", len(peers), err)
	}

	if err := s.DeleteUser("alice"); err != nil {
		t.Fatal(err)
	}
	replacement, err := s.AddUserPeer("alice", "phone", policy.DefaultRoute(), subnet)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.IssueLink("alice")
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.ResolveAccount(token)
	if err != nil || next.Generation == before.Generation || next.Generation == "" {
		t.Fatalf("replacement generation: %+v, %v", next, err)
	}
	if _, _, err := s.AccountDevices(before.Generation); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted account lookup: %v", err)
	}
	// Each write retains the identity selected before the account changed.
	if _, err := s.AddAccountPeer(before, "new", policy.DefaultRoute(), subnet); !errors.Is(err, ErrNotFound) {
		t.Errorf("add by deleted account: %v", err)
	}
	if _, err := s.SetPeerRoute(peers[0], nl); !errors.Is(err, ErrNotFound) {
		t.Errorf("set route by deleted peer ID: %v", err)
	}
	if err := s.DeletePeerByID(peers[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete by deleted peer ID: %v", err)
	}
	_, peers, err = s.AccountDevices(next.Generation)
	if err != nil || len(peers) != 1 || peers[0].ID != replacement.ID || !reflect.DeepEqual(peers[0].Route, replacement.Route) {
		t.Errorf("replacement account's devices changed: count %d, err %v", len(peers), err)
	}
}
