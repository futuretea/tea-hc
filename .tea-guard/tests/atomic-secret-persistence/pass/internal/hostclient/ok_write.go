package hostclient

import "github.com/futuretea/tea-hc/internal/daemon"

func okWrite(p string, b []byte) error { return daemon.AtomicWriteFileNoSymlink(p, b, 0o600) }
