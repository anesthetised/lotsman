package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"
)

// A user's link is the secret in the address of their page, /u#<token>. It
// lets whoever holds it download the user's configs and change their
// devices, so it is kept like a password: 256 random bits, only their
// SHA-256 in the database, and the token itself shown once, when issued.

// TokenLen is the length of a link token: 32 bytes in unpadded base64url.
const TokenLen = 43

// IssueLink gives the user a new link and revokes the one they had. The
// token it returns is not stored anywhere and cannot be shown again.
// ErrNotFound if there is no such user.
func (s *Store) IssueLink(user string) (string, error) {
	raw := make([]byte, 32)
	rand.Read(raw) // never fails: it crashes the program instead
	token := base64.RawURLEncoding.EncodeToString(raw)
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	userID, err := userID(tx, user)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.Exec(`UPDATE user_links SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`, now, userID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO user_links (user_id, token_hash, created_at) VALUES (?, ?, ?)`, userID, hashToken(token), now); err != nil {
		return "", err
	}
	return token, tx.Commit()
}

// RevokeLink ends the user's link, if they have one. ErrNotFound if there
// is no such user.
func (s *Store) RevokeLink(user string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	userID, err := userID(tx, user)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE user_links SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
		time.Now().UTC().Format(time.RFC3339), userID); err != nil {
		return err
	}
	return tx.Commit()
}

// LinkAccount identifies an account across requests and link rotations. The
// first issued link's hash is unique and retained until the account is deleted.
// SQLite may reuse a deleted user's row ID, but a new account has new links.
type LinkAccount struct {
	Name       string
	Generation string
}

// ResolveLink returns the current owner name of an active link.
func (s *Store) ResolveLink(token string) (string, error) {
	account, err := s.ResolveAccount(token)
	return account.Name, err
}

// ResolveAccount resolves an active token and its account generation in one
// snapshot. Existing link rows already hold everything this requires.
func (s *Store) ResolveAccount(token string) (LinkAccount, error) {
	if !ValidToken(token) {
		return LinkAccount{}, ErrNotFound
	}
	var a LinkAccount
	err := s.db.QueryRow(`SELECT u.name, (SELECT hex(first.token_hash) FROM user_links first
		WHERE first.user_id = u.id ORDER BY first.id LIMIT 1)
		FROM user_links l JOIN users u ON u.id = l.user_id
		WHERE l.token_hash = ? AND l.revoked_at IS NULL`, hashToken(token)).Scan(&a.Name, &a.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return LinkAccount{}, ErrNotFound
	}
	return a, err
}

// accountUserID is the owner of the link hash the panel resolved. Revocation
// is checked by ResolveLink on the panel's usual schedule. Deletion removes
// every link immediately, including the row that identifies the account.
const accountUserID = `SELECT l.user_id FROM user_links l WHERE l.token_hash = unhex(?)
	AND l.id = (SELECT first.id FROM user_links first WHERE first.user_id = l.user_id ORDER BY first.id LIMIT 1)`

// AccountDevices reads the account, its rights and its devices from the same
// database snapshot. A deleted account never resolves to its replacement.
func (s *Store) AccountDevices(generation string) (User, []Peer, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return User{}, nil, err
	}
	defer tx.Rollback()
	users, err := queryUsers(tx, "WHERE u.id = ("+accountUserID+")", generation)
	if err != nil {
		return User{}, nil, err
	}
	if len(users) == 0 {
		return User{}, nil, ErrNotFound
	}
	u := users[0]
	peers, err := queryPeers(tx, "WHERE p.user_id = ?", u.ID)
	return u, peers, err
}

// ValidToken reports whether token has the form IssueLink gives tokens.
func ValidToken(token string) bool {
	if len(token) != TokenLen {
		return false
	}
	_, err := base64.RawURLEncoding.Strict().DecodeString(token)
	return err == nil
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func userID(tx *sql.Tx, name string) (int64, error) {
	var id int64
	err := tx.QueryRow(`SELECT id FROM users WHERE name = ?`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}
