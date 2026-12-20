package branvil

import "testing"

func TestSpaceThresholdsRecoverIndependently(t *testing.T) {
	r := spaceRow{Daily: map[string]*spacePoint{}}
	for i, v := range []struct {
		peak  uint64
		state string
	}{
		{84999, "normal"}, {85000, "caution"}, {89999, "caution"}, {90000, "warning"}, {84000, "warning"}, {85000, "warning"}, {86000, "caution"}, {0, "caution"}, {0, "caution"}, {0, "normal"}, {95000, "warning"},
	} {
		p := &spacePoint{Peak: v.peak, Limit: 100000, At: "2026-12-01"}
		r.add(p, "2026-11-30")
		if r.State != v.state || i == 10 && r.Alert != p {
			t.Fatal(i, r)
		}
	}
	if r.Daily["2026-12-01"].Peak != 95000 {
		t.Fatal(r.Daily)
	}
}
