package hostclient

import "os"

func badWrite(p string, b []byte) error { return os.WriteFile(p, b, 0o600) }
