//go:build darwin

package teabridge

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

func defaultPeerUID(conn *net.UnixConn) (uint32, error) {
	rawConn, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Xucred
	var sockErr error
	if err := rawConn.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if sockErr != nil {
		return 0, fmt.Errorf("teabridge: LOCAL_PEERCRED failed: %w", sockErr)
	}
	return cred.Uid, nil
}
