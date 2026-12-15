package core

import (
	"strings"
	"testing"
)

// 【+234】bytevc2-only 判定：drpys 在选档失败时靠它决定要不要补查 codec_type。
// 锁定三个语义：全 App 私有编码 → true；只要有一档 h264/hevc → false；
// 完全没有档位 → false（那不是编码不兼容，补查无意义）。
func TestHgDrpyOnlyAppCodec(t *testing.T) {
	onlyApp := map[string]any{
		"video_list": []any{
			hgDrpyMediaListItem("bytevc2", 1280, 720, "720p", "https://a.fqnovelvod.com/1.m3u8", ""),
			hgDrpyMediaListItem("bytevc2", 640, 360, "360p", "https://a.fqnovelvod.com/2.m3u8", ""),
		},
	}
	if !hgDrpyOnlyAppCodec(onlyApp) {
		t.Error("整组 bytevc2 应判定为 need-negotiate")
	}

	mixed := map[string]any{
		"video_list": []any{
			hgDrpyMediaListItem("bytevc2", 1280, 720, "720p", "https://a.fqnovelvod.com/1.m3u8", ""),
			hgDrpyMediaListItem("h265", 1280, 720, "720p", "https://a.fqnovelvod.com/2.m3u8", ""),
		},
	}
	if hgDrpyOnlyAppCodec(mixed) {
		t.Error("含 h265 时不应判定为 need-negotiate")
	}

	if hgDrpyOnlyAppCodec(map[string]any{"video_list": []any{}}) {
		t.Error("空档位不应触发 codec_type 补查")
	}
}

// codec_type 必须追加到既有 query（fallback_api 自带一长串签名参数），
// 且重复调用时覆盖而非追加第二个同名参数。
func TestHgDrpyWithCodecType(t *testing.T) {
	source := "https://vas-lf-x.snssdk.com/video/fplay/1/abc/model?aid=8662&auth_key=xyz"
	target, err := hgDrpyWithCodecType(source, "1")
	if err != nil {
		t.Fatalf("hgDrpyWithCodecType 失败: %v", err)
	}
	if !strings.Contains(target, "codec_type=1") {
		t.Errorf("缺少 codec_type=1: %s", target)
	}
	if !strings.Contains(target, "aid=8662") || !strings.Contains(target, "auth_key=xyz") {
		t.Errorf("原有 query 参数被破坏: %s", target)
	}
	if !strings.HasPrefix(target, "https://vas-lf-x.snssdk.com/video/fplay/1/abc/model?") {
		t.Errorf("host/path 不应改变: %s", target)
	}

	// 已有 codec_type 时覆盖（不应出现两个 codec_type）
	again, err := hgDrpyWithCodecType(target, "3")
	if err != nil {
		t.Fatalf("二次设置失败: %v", err)
	}
	if strings.Count(again, "codec_type=") != 1 || !strings.Contains(again, "codec_type=3") {
		t.Errorf("codec_type 应被覆盖为 3 且只有一个: %s", again)
	}
}
