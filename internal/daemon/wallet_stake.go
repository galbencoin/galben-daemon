package daemon

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	api "galben.org/node/walletapi"
	"galben.org/wallet"
)

// maxWalletStakeFile is the maximum size of the JSON files.
const maxWalletStakeFile = 128 << 10

// stakeRequestFile is the JSON form of a stake request.
type stakeRequestFile struct {
	ChainID, Genesis, Parent, Producer, Source, Amount, Fee string
}

// stakePolicyFile is the JSON form of a staking policy.
type stakePolicyFile struct {
	SourceAddress                                     string
	AllowedProducers                                  []string
	MaximumStake, MaximumFee, MinimumRemainingBalance string
	ExpiresAt                                         time.Time
}

// checkWalletStakeFiles checks every path before the node starts.
func checkWalletStakeFiles(m modeOptions) error {
	paths := []string{m.walletFile, m.walletFile + ".lock", m.walletPasswordFile, m.walletStakeRequestFile, m.walletStakeOutputFile}
	if m.walletStakePolicyFile != "" {
		paths = append(paths, m.walletStakePolicyFile)
	}
	if err := checkDistinctWalletFiles(paths); err != nil {
		return err
	}
	for _, path := range []string{m.walletFile, m.walletPasswordFile, m.walletStakeRequestFile, m.walletStakePolicyFile} {
		if path != "" {
			if _, err := privateWalletFile(path); err != nil {
				return err
			}
		}
	}
	if _, err := privateWalletFile(m.walletFile + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return newWalletDestination(m.walletStakeOutputFile)
}

// readStakeJSON reads a strict JSON object into result.
func readStakeJSON(path string, result any) error {
	raw, err := readWalletInput(path, nil, maxWalletStakeFile)
	if err != nil {
		return err
	}
	defer clear(raw)
	// Reject duplicate fields (including case aliases) before typed decoding.
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return wallet.ErrInvalid
	}
	seen := make(map[string]bool)
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		name = strings.ToLower(name)
		if err != nil || !ok || seen[name] {
			return wallet.ErrInvalid
		}
		seen[name] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return wallet.ErrInvalid
		}
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return wallet.ErrInvalid
	}
	// The fields are unique, so decode the same bytes into the final type.
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(result); err != nil {
		return wallet.ErrInvalid
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return wallet.ErrInvalid
	}
	return nil
}

// decodeStakeHex decodes a value of the exact length of dst.
func decodeStakeHex(value string, dst []byte) bool {
	if len(value) != 2*len(dst) {
		return false
	}
	n, err := hex.Decode(dst, []byte(value))
	return err == nil && n == len(dst)
}

// readStakeRequest reads and validates a stake request.
func readStakeRequest(path string) (wallet.StakeRequest, error) {
	var f stakeRequestFile
	var r wallet.StakeRequest
	if err := readStakeJSON(path, &f); err != nil {
		return r, err
	}
	if !decodeStakeHex(f.ChainID, r.Network.ChainID[:]) || !decodeStakeHex(f.Genesis, r.Network.Genesis[:]) ||
		!decodeStakeHex(f.Parent, r.Parent[:]) || !decodeStakeHex(f.Producer, r.Producer[:]) || r.Producer == (wallet.PublicKey{}) {
		return r, wallet.ErrInvalid
	}
	address, err := wallet.DecodeAddress(f.Source)
	if err != nil {
		return r, wallet.ErrInvalid
	}
	canonical, err := wallet.EncodeAddress(address)
	if err != nil || canonical != f.Source {
		return r, wallet.ErrInvalid
	}
	r.Source = f.Source
	r.Amount, err = wallet.ParseAmount(f.Amount)
	if err != nil || r.Amount == (wallet.Amount{}) {
		return r, wallet.ErrInvalid
	}
	r.Fee, err = wallet.ParseAmount(f.Fee)
	if err != nil || !api.ValidFee(r.Fee) {
		return r, wallet.ErrInvalid
	}
	return r, nil
}

// readStakePolicy reads and validates a staking policy.
func readStakePolicy(path string) (wallet.StakePolicy, error) {
	var f stakePolicyFile
	var p wallet.StakePolicy
	if err := readStakeJSON(path, &f); err != nil {
		return p, err
	}
	ttl := time.Until(f.ExpiresAt)
	if ttl <= 0 || ttl > maxWalletUnlockSeconds*time.Second || len(f.AllowedProducers) == 0 || len(f.AllowedProducers) > 16 {
		return p, wallet.ErrPolicy
	}
	seen := make(map[wallet.PublicKey]bool)
	for _, value := range f.AllowedProducers {
		var pk wallet.PublicKey
		if !decodeStakeHex(value, pk[:]) || pk == (wallet.PublicKey{}) || seen[pk] {
			return p, wallet.ErrPolicy
		}
		seen[pk] = true
		p.AllowedProducers = append(p.AllowedProducers, pk)
	}
	var err error
	p.MaximumStake, err = wallet.ParseAmount(f.MaximumStake)
	if err != nil || p.MaximumStake == (wallet.Amount{}) {
		return p, wallet.ErrPolicy
	}
	p.MaximumFee, err = wallet.ParseAmount(f.MaximumFee)
	if err != nil || !api.ValidFee(p.MaximumFee) {
		return p, wallet.ErrPolicy
	}
	p.MinimumRemainingBalance, err = wallet.ParseAmount(f.MinimumRemainingBalance)
	if err != nil {
		return p, wallet.ErrPolicy
	}
	p.SourceAddress, p.ExpiresAt, p.Enabled = f.SourceAddress, f.ExpiresAt, true
	return p, nil
}

// This is an explicit local authorization, not a mempool transaction or a
// grant of wallet access to the miner. The signed bytes are never logged.
func authorizeWalletStake(ctx context.Context, w *wallet.Wallet, b api.Backend, m modeOptions) (bool, error) {
	w.Lock()
	defer w.Lock()
	if w.Mode() == wallet.WatchOnly {
		return false, wallet.ErrLocked
	}
	if err := checkWalletStakeFiles(m); err != nil {
		return false, err
	}
	req, err := readStakeRequest(m.walletStakeRequestFile)
	if err != nil {
		return false, err
	}
	tip, err := syncWallet(ctx, w, b)
	if err != nil {
		return false, err
	}
	if req.Network != tip.Network || req.Parent != tip.Hash {
		return false, wallet.ErrPolicy
	}
	var raw []byte
	// Without a policy, open a full session only for this signature.
	if m.walletStakePolicyFile == "" {
		if err := unlockLocalWallet(w, m); err != nil {
			return false, err
		}
		if err := stableWalletTip(ctx, b, tip); err != nil {
			return false, err
		}
		raw, err = w.AuthorizeStake(req)
	} else {
		// With a policy, the session can only sign what the policy allows.
		policy, err := readStakePolicy(m.walletStakePolicyFile)
		if err != nil {
			return false, err
		}
		info, err := privateWalletFile(m.walletFile)
		if err != nil {
			return false, err
		}
		password, err := readWalletPassword(m.walletPasswordFile, info)
		if err != nil {
			return false, err
		}
		defer clear(password)
		if err := w.UnlockStaking(password, policy); err != nil {
			return false, err
		}
		if err := stableWalletTip(ctx, b, tip); err != nil {
			return false, err
		}
		raw, err = w.AuthorizeAutomaticStake(req)
		if err != nil {
			return false, err
		}
	}
	if err != nil {
		return false, err
	}
	defer clear(raw)
	if err := stableWalletTip(ctx, b, tip); err != nil {
		return false, err
	}
	return savePrivateWalletOutput(m.walletStakeOutputFile, ".galbend-stake-*", func(f *os.File) error {
		_, err := f.Write(raw)
		return err
	})
}
