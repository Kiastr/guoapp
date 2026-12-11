package core

import (
	"testing"
)

// TestHongguoVidsDegraded 覆盖官网详情页 vid_list 的退化判定（2026-11-27 变更）：
// v1_ 前缀、数量少于标称总集数都应判为退化；正常纯数字完整列表不退化。
func TestHongguoVidsDegraded(t *testing.T) {
	cases := []struct {
		name     string
		vids     []any
		detail   map[string]any
		degraded bool
	}{
		{
			name:     "v1_前缀退化为3集",
			vids:     []any{"v1_vu15z8u7", "v1_6DtWrn4", "v1_XBX5Oj"},
			detail:   map[string]any{"episode_cnt": "110"},
			degraded: true,
		},
		{
			name:     "纯数字但只有3集且标称110集",
			vids:     []any{"7709114790714543128", "7709114790714543129", "7709114790714543130"},
			detail:   map[string]any{"episode_cnt": "110"},
			degraded: true,
		},
		{
			name:     "纯数字完整列表不退化",
			vids:     []any{"7709114790714543128", "7709114790714543129", "7709114790714543130"},
			detail:   map[string]any{"episode_cnt": "3"},
			degraded: false,
		},
		{
			name:     "空vid_list不误判为退化（由调用方按空错误处理）",
			vids:     []any{},
			detail:   map[string]any{"episode_cnt": "110"},
			degraded: false,
		},
		{
			name:     "总集数缺失时仅凭id格式判断",
			vids:     []any{"v1_abc"},
			detail:   map[string]any{},
			degraded: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hongguoVidsDegraded(tc.vids, tc.detail); got != tc.degraded {
				t.Fatalf("got %v, want %v", got, tc.degraded)
			}
		})
	}
}
