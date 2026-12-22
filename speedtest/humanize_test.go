package speedtest

import "testing"

func TestHumanizeMbps(t *testing.T) {
	for _, tc := range []struct {
		mbps float64
		mebi bool
		want string
	}{
		{100, false, "12.50 MB/s"},
		{100, true, "11.92 MB/s"},
		{4, false, "500.00 KB/s"},
		{4, true, "488.28 KB/s"},
		{0.004, false, "500.00 bytes/s"},
		{0.004, true, "500.00 bytes/s"},
		{10000, false, "1.25 GB/s"},
		{10000, true, "1.16 GB/s"},
	} {
		if got := humanizeMbps(tc.mbps, tc.mebi); got != tc.want {
			t.Errorf("humanizeMbps(%v, %t) = %s, want %s", tc.mbps, tc.mebi, got, tc.want)
		}
	}
}
