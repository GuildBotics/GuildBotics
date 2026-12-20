package branvil

import "testing"

func TestSpaceThresholdsRecoverIndependently(t *testing.T) {
	r := spaceRow{Daily: map[string]*spacePoint{}}
	var points []*spacePoint
	for i, v := range []struct {
		peak         uint64
		level, state string
		source       int // Step that triggered the active alert, or -1.
	}{
		{84999, "normal", "normal", -1},
		{85000, "caution", "caution", 1},
		{89999, "caution", "caution", 1},
		{90000, "warning", "warning", 3},
		{84000, "normal", "warning", 3},
		{85000, "caution", "warning", 3},
		{86000, "caution", "caution", 1},
		{0, "normal", "caution", 1},
		{0, "normal", "caution", 1},
		{0, "normal", "normal", -1},
		{95000, "warning", "warning", 10},
	} {
		p := &spacePoint{Peak: v.peak, Limit: 100000, At: "2026-12-01"}
		points = append(points, p)
		r.add(p, "2026-11-30")
		var source *spacePoint
		if v.source >= 0 {
			source = points[v.source]
		}
		if r.Latest.Level != v.level || r.State != v.state || r.Alert != source {
			t.Fatalf("step %d: latest %s, state %s, alert %+v", i, r.Latest.Level, r.State, r.Alert)
		}
	}
	if r.Daily["2026-12-01"].Peak != 95000 {
		t.Fatal(r.Daily)
	}
}
