//go:build !unix

package daemon

import "os"

// walletSignalsSupported makes the daemon reject the control option.
const walletSignalsSupported = false

// These functions do nothing without POSIX signals.
func subscribeWalletSignals() (<-chan os.Signal, func()) { return nil, func() {} }
func walletSignalAction(os.Signal) string                { return "" }
