package executor

import "testing"

func TestSpacePeakSurvivesCleanup(t *testing.T) {
	var m spaceMeter
	m.observe("disk 8192 6000 2000 75% /work\ntmpfs 100 90 10 90% /tmp", 1, true)
	m.observe("disk 8192 6900 1100 87% /work", 1, false)
	m.observe("disk 8192 5000 3000 63% /work\ntmpfs 100 5 95 5% /tmp", 1, false)
	if m.spaces.Work.Peak != 900<<10 || m.spaces.Work.Limit != 1<<20 || m.spaces.Tmp.Peak != 90<<10 || m.spaces.Tmp.Limit != 100<<10 {
		t.Fatal(m.spaces.Work, m.spaces.Tmp)
	}
	var unknown spaceMeter
	unknown.observe("disk 8192 6900 1100 87% /work", 1, false)
	if unknown.spaces.Work != nil {
		t.Fatal("no baseline")
	}
}
