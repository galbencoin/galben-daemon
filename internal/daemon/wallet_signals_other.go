//go:build !unix

package daemon

import "os"

const walletSignalsSupported = false

func subscribeWalletSignals() (<-chan os.Signal, func()) { return nil, func() {} }
func walletSignalAction(os.Signal) string                { return "" }
