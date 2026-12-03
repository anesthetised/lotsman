package store

import (
	"time"
)

// RouteReason is why a device's exit changed.
type RouteReason string

const (
	RouteInitial      RouteReason = "initial"       // the daemon placed the device as it started, or the device is new
	RouteExitDown     RouteReason = "exit_down"     // the previous exit failed its probes
	RouteExitDegraded RouteReason = "exit_degraded" // the previous exit failed its transfer probes
	RouteExitRemoved  RouteReason = "exit_removed"  // the previous exit left the configuration
	RouteSubscription RouteReason = "subscription"  // the previous exit's subscription expired or its quota ran out
	RouteRights       RouteReason = "rights"        // the user's allowed exits changed
	RouteChanged      RouteReason = "route"         // the device's route changed
	RouteBetter       RouteReason = "better"        // a preferred or faster exit became available
	RouteAvailable    RouteReason = "available"     // the device was blocked and an exit became available
)

// RouteChange is one change of a device's exit. From or To is "" when the
// device was or became blocked: no exit its route allows was available.
type RouteChange struct {
	PeerID   int64
	Time     time.Time
	From, To string
	Reason   RouteReason
}

// AddRouteChange logs one change.
func (s *Store) AddRouteChange(c RouteChange) error {
	_, err := s.db.Exec(`INSERT INTO route_changes (peer_id, ts, from_upstream, to_upstream, reason) VALUES (?, ?, ?, ?, ?)`,
		c.PeerID, c.Time.Unix(), c.From, c.To, string(c.Reason))
	return err
}

// RouteChanges returns a device's changes in [from, to) in time order,
// preceded by the latest one before from, if any, which says where the
// device was at from.
func (s *Store) RouteChanges(peerID int64, from, to time.Time) ([]RouteChange, error) {
	rows, err := s.db.Query(`SELECT ts, from_upstream, to_upstream, reason FROM (
			SELECT id, ts, from_upstream, to_upstream, reason FROM route_changes WHERE peer_id = ?1 AND ts < ?2
				ORDER BY ts DESC, id DESC LIMIT 1)
		UNION ALL
		SELECT ts, from_upstream, to_upstream, reason FROM (
			SELECT id, ts, from_upstream, to_upstream, reason FROM route_changes WHERE peer_id = ?1 AND ts >= ?2 AND ts < ?3)
		ORDER BY ts`, peerID, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RouteChange
	for rows.Next() {
		var ts int64
		var reason string
		c := RouteChange{PeerID: peerID}
		if err := rows.Scan(&ts, &c.From, &c.To, &reason); err != nil {
			return nil, err
		}
		c.Time, c.Reason = time.Unix(ts, 0).UTC(), RouteReason(reason)
		out = append(out, c)
	}
	return out, rows.Err()
}
