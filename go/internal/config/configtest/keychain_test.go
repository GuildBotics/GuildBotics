package configtest

import (
	"testing"
)

// recorder is a test that records its failures instead of failing.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Error(args ...any) { r.failures = append(r.failures, args[0].(string)) }

func TestTheUntouchableKeychainFailsTheTestThatUsesIt(t *testing.T) {
	t.Parallel()
	test := &recorder{TB: t}
	keychain := UntouchableKeychain(test)
	if _, found, err := keychain.Read(); found || err == nil {
		t.Errorf("Read gave found=%v err=%v", found, err)
	}
	if err := keychain.Create("key"); err == nil {
		t.Error("Create succeeded")
	}
	if want := []string{"the keychain was read", "the keychain was written"}; len(test.failures) != 2 ||
		test.failures[0] != want[0] || test.failures[1] != want[1] {
		t.Errorf("failures %v, want %v", test.failures, want)
	}
}
