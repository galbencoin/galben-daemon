// Division of a genesis withdrawal into transactions, and limits of the plans.

package daemon

import (
	"log/slog"
	"math/big"
	"math/rand/v2"
	"testing"
	"time"

	api "galben.org/node/walletapi"
	"galben.org/rpc"
	"galben.org/wallet"
)

// reserves numbers the issuances from one.
func reserves(free []int64) []reserve {
	var funds []reserve
	for i, n := range free {
		funds = append(funds, reserve{wallet.ID{byte(i + 1)}, big.NewInt(n)})
	}
	return funds
}

func TestSplitWithdrawal(t *testing.T) {
	const minimum, whole = api.MinimumPayment, 100_000_000
	split := func(requested int64, free ...int64) []int64 {
		t.Helper()
		var amounts []int64
		seen := make(map[wallet.ID]bool)
		left := requested
		for _, p := range splitWithdrawal(reserves(free), big.NewInt(requested)) {
			n := p.amount.Units().Int64()
			if seen[p.issuance] || n < minimum || n > free[p.issuance[0]-1] {
				t.Fatal("invalid part", requested, free, n)
			}
			seen[p.issuance] = true
			left -= n
			amounts = append(amounts, n)
		}
		if amounts != nil && left != 0 {
			t.Fatal("wrong total", requested, free, amounts)
		}
		return amounts
	}
	for _, tc := range []struct {
		requested int64
		free      []int64
		want      []int64
	}{
		{whole / 2, []int64{whole, whole}, []int64{whole / 2}},
		{2 * whole, []int64{whole, whole, whole}, []int64{whole, whole}},
		{minimum, []int64{minimum}, []int64{minimum}},
		{whole, []int64{whole - 1}, nil},
		{1, []int64{whole}, nil},
		// The first part leaves the minimum in its issuance, or for the next one.
		{whole - 1, []int64{whole, whole}, []int64{whole - minimum - 1, minimum}},
		{whole + 1, []int64{whole, whole}, []int64{whole - minimum, minimum + 1}},
		// There is only one issuance, so the remainder cannot be avoided.
		{whole - 1, []int64{whole}, []int64{whole - 1}},
	} {
		got := split(tc.requested, tc.free...)
		if len(got) != len(tc.want) {
			t.Fatal(tc, got)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatal(tc, got)
			}
		}
	}
	// Larger issuances always allow a withdrawal without wasting anything.
	random := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		var free []int64
		var total int64
		for range 2 + random.IntN(8) {
			n := 3*minimum + random.Int64N(5*minimum)
			free = append(free, n)
			total += n
		}
		requested := max(minimum, random.Int64N(total/2))
		if split(requested, free...) == nil {
			t.Fatal("funds not found", requested, free)
		}
		for _, p := range splitWithdrawal(reserves(free), big.NewInt(requested)) {
			if left := free[p.issuance[0]-1] - p.amount.Units().Int64(); left != 0 && left < minimum {
				t.Fatal("remainder wasted", requested, free, left)
			}
		}
	}
}

func TestPlanLimits(t *testing.T) {
	s := &activeWallet{}
	old := &transferPlan{id: "old", expires: time.Now().Add(-time.Second)}
	s.plans = []*transferPlan{old}
	for range maxOpenPlans + 5 {
		s.keep(&transferPlan{expires: time.Now().Add(time.Minute)})
	}
	if len(s.plans) != maxOpenPlans || s.plans[0] == old {
		t.Fatal(len(s.plans))
	}
	for range maxSentPlans + 5 {
		p := &transferPlan{expires: time.Now().Add(time.Minute)}
		s.keep(p)
		s.finish(p)
	}
	if len(s.plans) != maxOpenPlans-1 || len(s.sent) != maxSentPlans {
		t.Fatal(len(s.plans), len(s.sent))
	}
	s.plans = []*transferPlan{old}
	m := newWalletManager(arguments{}, nil, slog.New(slog.DiscardHandler))
	if _, err := m.send(t.Context(), "old", s); err == nil || err.(*rpc.Error).Code != rpc.CodePlanNotFound {
		t.Fatal("expired plan accepted", err)
	}
}
