//go:build unix

package daemon

import (
	"os"
	"os/signal"
	"syscall"
)

// walletSignalsSupported enables the control option on this platform.
const walletSignalsSupported = true

// subscribeWalletSignals returns the control signals and a function to stop
// receiving them.
func subscribeWalletSignals() (<-chan os.Signal, func(), error) {
	ch := make(chan os.Signal, 8)
	signal.Notify(ch, syscall.SIGUSR1, syscall.SIGUSR2)
	return ch, func() { signal.Stop(ch) }, nil
}

// walletSignalAction translates a signal into an action.
func walletSignalAction(sig os.Signal) string {
	switch sig {
	case syscall.SIGUSR1:
		return "lock"
	case syscall.SIGUSR2:
		return "unlock"
	default:
		return ""
	}
}
