//go:build !darwin && !linux

package hostsvc

import "errors"

var errUnsupportedPlatform = errors.New("hostsvc: background service management is only supported on macOS and Linux")

func platformSupported() bool                    { return false }
func platformServicePath(_ string) string        { return "" }
func populatePlatformStatus(_ Paths, _ *ServiceStatus) {}
func platformInstall(_ Paths, _ string) error    { return errUnsupportedPlatform }
func platformStart(_ Paths) error                { return errUnsupportedPlatform }
func platformStop(_ Paths) error                 { return errUnsupportedPlatform }
func platformRestart(_ Paths) error              { return errUnsupportedPlatform }
func platformUninstall(_ Paths) error            { return errUnsupportedPlatform }
