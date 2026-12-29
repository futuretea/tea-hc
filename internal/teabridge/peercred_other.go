//go:build !darwin && !linux

package teabridge

import (
	"errors"
	"net"
)

func defaultPeerUID(_ *net.UnixConn) (uint32, error) {
	return 0, errors.New("teabridge: peer uid verification unsupported on this OS")
}
