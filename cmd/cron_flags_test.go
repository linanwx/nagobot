package cmd

import (
	"testing"

	cronsvc "github.com/linanwx/nagobot/cron"
)

func TestCronFlagsRejectReportingToCron(t *testing.T) {
	defer func() { commonAgent, commonWakeSession, commonDirectWake = "", "", false }()
	cases := []struct {
		target string
		direct bool
		ok     bool
	}{
		{"cron:brief", false, false},
		{" cron:brief ", false, false},
		{"telegram:99", false, true},
		{"", false, true},
		{"cron:brief", true, true}, // inject mode does not report
	}
	for _, tc := range cases {
		commonWakeSession, commonDirectWake = tc.target, tc.direct
		if err := applyCommonJobFlags(&cronsvc.Job{ID: "a"}); (err == nil) != tc.ok {
			t.Errorf("target %q direct %v: err = %v, want ok=%v", tc.target, tc.direct, err, tc.ok)
		}
	}
}
