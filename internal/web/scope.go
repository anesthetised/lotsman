package web

import (
	"net/http"

	"github.com/anesthetised/lotsman/api/lotsman/v1/lotsmanv1connect"
)

// Scope is who may call an RPC through the panel.
type Scope int

const (
	// Internal RPCs are the panel's own: a browser never reaches them.
	Internal Scope = iota
	// Public RPCs answer anyone.
	Public
	// Operator RPCs need a signed-in operator.
	Operator
	// User RPCs need a user's link; the daemon gets the account generation in the
	// Lotsman-Account header.
	User
)

func (s Scope) String() string {
	switch s {
	case Internal:
		return "internal"
	case Public:
		return "public"
	case Operator:
		return "operator"
	case User:
		return "user"
	}
	return "unknown"
}

// Scopes holds every RPC of lotsman.v1 that the panel forwards. An RPC
// missing from it is refused; a test fails until a new RPC gets a scope.
var Scopes = map[string]Scope{
	lotsmanv1connect.StatusServiceWatchProcedure:              Operator,
	lotsmanv1connect.StatusServiceReportOutlineUsageProcedure: Internal,

	lotsmanv1connect.HistoryServiceUpstreamProcedure:     Operator,
	lotsmanv1connect.HistoryServicePeerProcedure:         Operator,
	lotsmanv1connect.HistoryServiceRouteChangesProcedure: Operator,

	lotsmanv1connect.HostServiceWatchProcedure:   Operator,
	lotsmanv1connect.HostServiceHistoryProcedure: Operator,

	lotsmanv1connect.ConnectionServiceWatchProcedure: Operator,

	lotsmanv1connect.IncidentServiceListProcedure: Operator,

	lotsmanv1connect.UserServiceListProcedure:         Operator,
	lotsmanv1connect.UserServiceAddUserProcedure:      Operator,
	lotsmanv1connect.UserServiceSetRightsProcedure:    Operator,
	lotsmanv1connect.UserServiceAddDeviceProcedure:    Operator,
	lotsmanv1connect.UserServiceSetRouteProcedure:     Operator,
	lotsmanv1connect.UserServiceRemoveDeviceProcedure: Operator,
	lotsmanv1connect.UserServiceRemoveUserProcedure:   Operator,
	lotsmanv1connect.UserServiceGetConfigProcedure:    Operator,
	lotsmanv1connect.UserServiceIssueLinkProcedure:    Operator,
	lotsmanv1connect.UserServiceRevokeLinkProcedure:   Operator,

	// The panel resolves a link itself before it sets Lotsman-Account.
	lotsmanv1connect.UserSelfServiceResolveLinkProcedure:     Internal,
	lotsmanv1connect.UserSelfServiceGetProcedure:             User,
	lotsmanv1connect.UserSelfServiceWatchProcedure:           User,
	lotsmanv1connect.UserSelfServiceAddDeviceProcedure:       User,
	lotsmanv1connect.UserSelfServiceSetRouteProcedure:        User,
	lotsmanv1connect.UserSelfServiceRemoveDeviceProcedure:    User,
	lotsmanv1connect.UserSelfServiceGetConfigProcedure:       User,
	lotsmanv1connect.UserSelfServiceUpstreamHistoryProcedure: User,
	lotsmanv1connect.UserSelfServiceRouteChangesProcedure:    User,
	lotsmanv1connect.UserSelfServicePeerHistoryProcedure:     User,
}

// operatorWatch identifies the long-running operator telemetry calls.
func operatorWatch(procedure string) bool {
	switch procedure {
	case lotsmanv1connect.StatusServiceWatchProcedure, lotsmanv1connect.HostServiceWatchProcedure, lotsmanv1connect.ConnectionServiceWatchProcedure:
		return true
	}
	return false
}

// Authenticator tells who sent a request: OperatorAuth with WithLinks in
// production.
type Authenticator interface {
	// Operator returns nil when r comes from a signed-in operator.
	Operator(r *http.Request) error
	// RecheckOperator verifies the same session without refreshing its idle time.
	RecheckOperator(r *http.Request) error
	// User returns the immutable generation of the account whose link r carries.
	User(r *http.Request) (string, error)
}
