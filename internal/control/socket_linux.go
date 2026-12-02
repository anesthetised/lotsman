package control

import (
	"net"
	"os/user"
	"strconv"
	"sync"

	"golang.org/x/sys/unix"
)

type peerListener struct {
	*net.UnixListener
	panelUser string
	mu        sync.Mutex
	panelUID  string
}

func panelListener(ln *net.UnixListener, panelUser string) net.Listener {
	return &peerListener{UnixListener: ln, panelUser: panelUser}
}

// Accept checks the identity the kernel recorded at connect time, before
// handing the connection to HTTP. A refused peer cannot stop the listener.
func (l *peerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		uid, err := peerUID(c)
		if err == nil && (uid == 0 || l.isPanel(uid)) {
			return c, nil
		}
		c.Close()
	}
}

func peerUID(c *net.UnixConn) (uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if sockErr != nil {
		return 0, sockErr
	}
	return cred.Uid, nil
}

// Cache the account for the listener's lifetime. Retry missing accounts:
// an operator can install the panel after the gateway is already running.
func (l *peerListener) isPanel(uid uint32) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.panelUID == "" {
		panel, err := user.Lookup(l.panelUser)
		if err != nil {
			return false
		}
		l.panelUID = panel.Uid
	}
	return l.panelUID == strconv.FormatUint(uint64(uid), 10)
}
