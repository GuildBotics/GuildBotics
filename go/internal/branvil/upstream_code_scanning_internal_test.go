package branvil

import "testing"

func TestCodeScanningThresholdsSeparateSecurityFromOtherAlerts(t *testing.T) {
	for _, test := range []struct {
		alerts, security, severity string
		level                      string
		want                       bool
	}{
		{"none", "none", "error", "", false},
		{"none", "none", "error", "critical", false},
		{"errors", "none", "error", "", true},
		{"errors", "all", "warning", "", false},
		{"errors_and_warnings", "none", "warning", "", true},
		{"errors_and_warnings", "none", "note", "", false},
		{"all", "none", "note", "", true},
		{"all", "critical", "error", "high", false},
		{"none", "critical", "error", "critical", true},
		{"none", "high_or_higher", "error", "high", true},
		{"none", "medium_or_higher", "error", "low", false},
		{"none", "all", "warning", "low", true},
	} {
		var alert githubScanAlert
		alert.Rule.Severity = test.severity
		if test.level != "" {
			alert.Rule.SecuritySeverity = &test.level
		}
		got, err := githubScanThreshold{Alerts: test.alerts, Security: test.security}.stops(&alert)
		if err != nil || got != test.want {
			t.Errorf("%+v: %t, %v", test, got, err)
		}
	}
}
