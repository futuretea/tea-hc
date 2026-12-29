//go:build linux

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
	var cred *unix.Ucred
	var sockErr error
	if err := rawConn.Control(func(fd uintptr) {
		cred, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if sockErr != nil {
		return 0, fmt.Errorf("teabridge: SO_PEERCRED failed: %w", sockErr)
	}
	return cred.Uid, nil
}
