//go:build linux && (amd64 || arm64)

package app

import (
	"testing"

	"chatterbox/internal/ops"
)

func TestParseConfirmJudgement(t *testing.T) {
	cases := []struct {
		text string
		want ops.ConfirmResult
	}{
		{"confirm", ops.ConfirmYes},
		{"Confirm.\n", ops.ConfirmYes},
		{"确认", ops.ConfirmYes},
		{"用户同意，所以 confirm", ops.ConfirmYes},
		{"cancel", ops.ConfirmNo},
		{"取消", ops.ConfirmNo},
		{"other", ops.ConfirmUnknown},
		{"其它情况", ops.ConfirmUnknown},
		{"", ops.ConfirmUnknown},
		{"无法判断", ops.ConfirmUnknown},
	}
	for _, c := range cases {
		if got := parseConfirmJudgement(c.text); got != c.want {
			t.Errorf("parseConfirmJudgement(%q) = %v,期望 %v", c.text, got, c.want)
		}
	}
}
