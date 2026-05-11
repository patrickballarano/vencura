package domain

import (
	"math/big"
	"testing"
)

func TestTx_AmountRoundTrip(t *testing.T) {
	cases := []*big.Int{
		big.NewInt(0),
		big.NewInt(1),
		big.NewInt(1_000_000_000_000_000_000), // 1 ETH in wei
		new(big.Int).Lsh(big.NewInt(1), 200),  // huge
	}
	for _, want := range cases {
		var tx Tx
		tx.SetAmount(want)
		got := tx.AmountBig()
		if got.Cmp(want) != 0 {
			t.Errorf("round trip: got %s, want %s", got, want)
		}
	}
}

func TestTx_AmountBig_EmptyOrBad(t *testing.T) {
	var tx Tx
	if tx.AmountBig().Sign() != 0 {
		t.Error("empty amount should return zero")
	}
	tx.Amount = "not-a-number"
	if tx.AmountBig().Sign() != 0 {
		t.Error("bad amount should return zero, not panic")
	}
}

func TestTx_SetAmount_Nil(t *testing.T) {
	var tx Tx
	tx.SetAmount(nil)
	if tx.Amount != "0" {
		t.Errorf("nil amount = %q, want %q", tx.Amount, "0")
	}
}
