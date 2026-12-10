package vm

import "testing"

func TestOnlyNamedCustomImagesForThisCPUAreCandidates(t *testing.T) {
	t.Parallel()
	const defaultImage = "node:24.22.1-bookworm"
	if !eligibleImage("local/agent:1", defaultImage, "arm64", "arm64") {
		t.Error("a named custom image for this CPU")
	}
	for _, c := range [][2]string{
		{defaultImage, "arm64"},
		{"local/agent@sha256:abcd", "arm64"},
		{"local/agent:1", "amd64"},
		{"local/agent:1", ""},
	} {
		if eligibleImage(c[0], defaultImage, c[1], "arm64") {
			t.Errorf("%v", c)
		}
	}
}
