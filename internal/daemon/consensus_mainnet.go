//go:build !testnet

package daemon

import "flag"

func registerConsensus(*flag.FlagSet, *arguments) error {
	return nil
}
