//go:build testnet

package daemon

import (
	"flag"

	"galben.org/node"
)

// registerConsensus adds the experimental flags and their compiled defaults.
func registerConsensus(f *flag.FlagSet, a *arguments) error {
	p, err := node.DefaultTestnetConsensus()
	if err != nil {
		return err
	}
	a.consensus = &p
	f.Uint64Var(&p.BaseDifficulty, "test-base-difficulty", p.BaseDifficulty, "Testnet base difficulty (greater than 1)")
	f.Uint64Var(&p.DifficultyGrowthInterval, "test-difficulty-growth-interval", p.DifficultyGrowthInterval, "Testnet difficulty growth interval in blocks (positive)")
	r, err := node.DefaultTestnetRules()
	if err != nil {
		return err
	}
	a.rules = &r
	f.Uint64Var(&r.MinimumBlockInterval, "test-minimum-block-interval", r.MinimumBlockInterval, "Ordinary block interval in seconds")
	f.Uint64Var(&r.ASRWindow, "test-asr-window", r.ASRWindow, "Maximum ASR ancestor count")
	f.Uint64Var(&r.StakeActivationHeight, "test-stake-activation-height", r.StakeActivationHeight, "First height requiring stake")
	f.Uint64Var(&r.StakeLockBlocks, "test-stake-lock-blocks", r.StakeLockBlocks, "Blocks before stake can be reused")
	f.Uint64Var(&r.BlockReconstructionTimeoutSeconds, "test-block-reconstruction-timeout-seconds", r.BlockReconstructionTimeoutSeconds, "Local compact block priority timeout in seconds")
	f.IntVar(&r.MaxBlockSize, "test-max-block-size", r.MaxBlockSize, "Maximum ordinary block size in bytes")
	f.IntVar(&r.MaxTransactionsPerBlock, "test-max-transactions-per-block", r.MaxTransactionsPerBlock, "Maximum transactions including rewards and deposits")
	f.IntVar(&r.MaxRecipientsPerTransaction, "test-max-recipients-per-transaction", r.MaxRecipientsPerTransaction, "Maximum recipients per batch transfer")
	f.Uint64Var(&a.config.PruneMiB, "test-prune-mib", a.config.PruneMiB, "Historical storage budget in MiB instead of --prune-gib, without its minimum (0 disables it)")
	return nil
}
