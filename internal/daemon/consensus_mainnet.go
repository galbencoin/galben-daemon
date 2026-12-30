//go:build !testnet

package daemon

import "flag"

// registerConsensus adds no flags in production builds.
func registerConsensus(*flag.FlagSet, *arguments) error {
	return nil
}
