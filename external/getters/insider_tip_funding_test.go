package getters

import "testing"

func TestInsiderTipFundingCents(t *testing.T) {
	for _, tc := range []struct {
		sats  int64
		rate  string
		cents int64
	}{
		{2100, "100000", 210}, {2100, "99999.99", 209}, {21, "10000", 0},
		{1000000, "123456.789", 123456}, {1000, "1e5", 100},
	} {
		got, err := insiderTipFundingCents(tc.sats, tc.rate)
		if err != nil || got != tc.cents {
			t.Errorf("quote %d at %s = %d, %v; want %d", tc.sats, tc.rate, got, err, tc.cents)
		}
	}
	for _, rate := range []string{"", "0", "-1", "NaN", "1000000001", "1e99"} {
		if _, err := insiderTipFundingCents(2100, rate); err == nil {
			t.Errorf("accepted rate %q", rate)
		}
	}
}
