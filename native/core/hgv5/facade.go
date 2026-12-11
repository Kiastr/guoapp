// Package hgv5 封装红果 2026-11-23 升级后的 V5 取流协议（对齐 Amor5207/lvguo-tv v2.0.8，GPL-3.0）。
//
// 背景：2026-11-23 起红果服务端收紧了 V5 取流身份与签名校验。旧的精简 Medusa 结构、
// 3 个签名头、22 字段 query 一律返回 HTTP 200 空 body。v2.0.8 用完整设备注册画像
// （device_id/install_id/cdid/openudid/clientudid + klink_egdi + app_alert_check 激活）、
// 完整扩展 Medusa + 25 位 sec_device_token、9 个安全头、36 字段 query 解决了该问题。
// 本包在沙箱实网验证：GET video_tab 返回 code=0 + 23KB 完整 video_model。
//
// 本包为纯标准库实现，作为独立子包引入，不改动既有取流/解析/健康度逻辑。
// 对外只暴露 FetchModel：返回与 legacy data[vid].video_model 兼容的响应 map，
// 由调用方复用既有的 fallback_api 解析、第二段取址与清晰度选择。
package hgv5

import (
	"context"

	play "duanjuapp/native/core/hgv5/play"
)

// FetchModel 用 v2.0.8 的 V5 身份+签名体系取 vid 的播放模型。
// 返回值形如 {"code":0,"data":{"<vid>":{"video_model":{...}, ...}}}，
// 与 provider_hongguo_drpy_media.go 的 hgDrpyFallbackFromModel 期望结构一致。
func FetchModel(ctx context.Context, videoID string) (map[string]any, error) {
	return play.PlayVideoTab(ctx, videoID)
}

// FetchModelLegacy 用 v2.0.8 的 V5 身份+签名体系请求**批量播放接口**
// POST /novel/player/multi_video_model/player/v1/（body 为 gzip 压缩的
// mixed_video_id_map 结构，键 1004 = 内容类型）。
//
// 【为什么需要这条】FetchModel 走的是 GET video_tab（无 body），而本函数走的是
// 同域不同 path 的 POST 批量端点：两者协议、端点、请求方法都不同，是真正独立的
// 两条取流通道。红果历史上多次出现「一个端点空 body、另一个仍有数据」的分裂状态，
// 因此 App 兜底线路用它作为第二条 V5 通道，避免与 drpys 同生共死。
//
// 返回值形如 {"code":0,"data":{"<vid>":{"video_model":{...}}}}，
// 与 FetchModel 的返回结构一致，可与既有 model 解析逻辑共用。
func FetchModelLegacy(ctx context.Context, videoID string) (map[string]any, error) {
	return play.PlayMultiModel(ctx, videoID, "player")
}

// FetchAllItems 取一部剧的完整数字分集 ID 列表（App 目录接口）。
// 用于网页详情页 vid_list 退化（只有前 3 集 / v1_ 前缀）时兜底。
// 移植自 tsukiyo-zero/hongguotv 2026-11-27 修复，复用本包 V5 签名栈。
// 返回值形如 ["7712033193213299736", ...]，顺序为第 1 集到末集。
func FetchAllItems(ctx context.Context, bookID string) ([]string, error) {
	return play.FetchAllItems(ctx, bookID)
}
