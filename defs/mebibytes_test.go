package defs

import (
	"math"
	"testing"
	"time"
)

// Mbps is the same unit with and without --mebibytes, which changes only the
// rate in bytes.
func TestMebibytesDoNotChangeMbps(t *testing.T) {
	for _, mebi := range []bool{false, true} {
		c := NewCounter()
		c.SetMebi(mebi)
		c.start = time.Now().Add(-1000 * time.Second)
		c.total.Store(12_500_000 * 1000)

		if got := c.AvgMbps(); math.Abs(got-100) > 0.1 {
			t.Errorf("mebi %t: 12500000 bytes a second are %.2f Mbps, want 100", mebi, got)
		}
	}
}
