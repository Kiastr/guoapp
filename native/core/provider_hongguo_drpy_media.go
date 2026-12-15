package core

// drpys 两段式取址链路（路线一，provider_hongguo_drpy_* 家族的网络出口）。
//
// 与既有链路的分工：
//   - 既有 resolveHongguoAppMedia 走 video_model/v1/ 单段（App 门，签名见 provider_hongguo_app.go）；
//   - 既有 resolveHongguoPlaybackAPI 走 djapi 备用接口（上游已断）；
//   - 本文件实现 drpys（实测可用）的两段式：
//     1) POST novel/player/multi_video_model/v1/，带 6 神签名头（hgDrpySignedVideoRequest），
//        从 data[vid].video_model.fallback_api 取第二段地址；
//     2) GET fallback_api（只带 UA，不带 Referer、不带签名头），
//        响应 video_info.data.video_list 给出各清晰度/编码片源；
//     3) spade_a 经 hgDrpyContentKey 派生 CENC key；
//        info.key_seed 存在时 hgDrpyDecryptSpadeURL 解出真实 CDN 地址；
//     4) 选档策略（codecRank + 清晰度）与 drpys download-quality.js 逐行对齐。
//
// 安全边界（对齐 drpys checkedUrl）：
//   - 接口请求域名限 fqnovel.com / snssdk.com；
//   - 最终 CDN 域名限 qznovelvod.com / fqnovelvod.com / douyinvod.com；
//   - 请求不跟随重定向到白名单外（POST 遇跳转直接按不安全处理）。
//
// 【上游源头仓库（GPL-3.0，按依赖层次；2026-11-18 汇总）】
//   - woshishiq1/drpys 提交 22261adfa314「up 2.0.4」—— drpys 原始 JS 框架：
//     两段式取址、download-quality.js 选档、checkedUrl 白名单的源头。本文件第三段
//     选档策略与域名校验逐行对齐它。
//   - N3urda/hongguoTV 提交 6672b55d5308ea1（0.16.6，GPL-3.0-only）—— v5 协议
//     （v04.10.03）签名常量与算法的直接来源。本项目移植其 AesV3 / hashF13 / Medusa
//     / Helios 到 provider_hongguo_v5.go，用上游黄金向量逐字节对拍通过。
//   - tsukiyo-zero/hongguoTV 提交 d3389947f —— PLAYBACK_V5.md 文档与 Kotlin 移植，
//     其「实现及来源」段注明源自 N3urda@6672b55，并保留 drpys 来源声明。
//   - 签名底层的 SM3 / proto / xmxor 复用本仓库已有的 drpy 实现；未引入第三方 VM、
//     研究工具、原生 SDK 或远程签名服务。
//
// 【上游更新跟踪（截至 2026-11-21，公开仓库提交历史实证）】
//   - N3urda/hongguoTV：锁定 6672b55（11-16）后更新到 c3fb7e5d（11-17，0.16.8）与
//     478f00683（11-19，0.16.10「playback recovery」）；后者只把空体+Retry-After 归为
//     退避、干净 transport + strict 重试，签名文件零改动。
//   - tsukiyo-zero/hongguoTV：d3389947（11-16 v5 修复）之后到 dbe677e1c（11-20，0.1.35）
//     把 GET video_tab 提到 POST 之前，POST 版本画像试到 74532/去 dr_scene——属同一加固
//     的不同应对，签名原语未变。
//   - jackotom/hongguo-drama：92df757ed（11-20，7.7）video_tab 改用 v5 bodyless GET 签名，
//     实网同一集出 1080P HEVC；ch6vip/novel-sound：695712f3b（11-19）同身份回退签名 GET。
//   - woshishiq1/drpys：2.0.7（11-13）新增短剧库脚本，签名协议未变。
//   - 结论：不是算法换代（v04.10.03 签名原语 11-16 起稳定），是匿名 POST 门被静默拒绝。
//     +209 的 v5 签名仍是上游最新；+213 在其上补 bodyless GET video_tab 空体回退，
//     与四家上游 11-19/20 的应对同向。
//   - 【+231 / 2026-11-23 协议再升级】服务端收紧 V5 身份+签名校验，上面四家全线空体
//     （各自 issue 炸锅、维护者仍在修）。唯一当日仍可播的源头是
//     Amor5207/lvguo-tv 提交 32fcdfdb54（v2.0.8，GPL-3.0）：完整设备注册画像
//     （71932 注册 + klink_egdi + app_alert_check 激活）、扩展 Medusa + 25 位
//     sec_device_token、9 安全头、36 字段 query、74332/7.4.3.32 取流画像。
//     其纯 Go 签名栈（internal/sign + internal/lvguoplay）原样搬入 native/core/hgv5，
//     实网验证 GET video_tab code=0 + 23KB video_model，端到端拿到可播 CDN 直链。
//
// 【+234 / 2026-12-15 上游跟踪】N3urda/hongguoTV 0.16.30（12-03，提交 b993185f39c5）
// 查明「全新匿名设备 HTTP 200 空 body」的根因是 V5 签名两处字段：外层 flags
// 4480000000000000 → 全零 8 字节、Medusa field21 312 → 369（对应 7.4.7.32 真机请求）。
// 改到 hgv5/sign/v5.go 后沙箱实测：video_tab 由空 body 恢复为 3/3 集出模型，drpys 首选
// 线路复活；POST multi_video_model（app 线路）同样正常。同版本 0.16.36（12-11，提交
// 1727044b，issue #206/#213）补了 bytevc2-only 时的兼容编码协商：同 fallback_api 加
// codec_type=1 出 h265、codec_type=3 出 bytevc1，已移植进 resolveHongguoDrpyMedia。
// 其余上游提交（tsukiyo / lvguo-core 3.3.x / drpys 2.0.7 / ch6vip）12-15 复核均未见
// 取流协议新变动；lvguo-core 仍走 Rust + CENC 网关架构，不跟。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"duanjuapp/native/core/hgv5"
)

const (
	// hgDrpyMediaReferer 是 drpys 给 CDN 请求设置的 Referer（novelquickapp.com）。
	hgDrpyMediaReferer = "https://novelquickapp.com/"
	// hgDrpyMixedVideoType 是 mixed_video_id_map 的内容类型键（drpys 固定 "1004"）。
	hgDrpyMixedVideoType = "1004"
	// hgDrpyMediaTimeout 对齐 drpys 的 12 秒 deadline。
	hgDrpyMediaTimeout = 12 * time.Second
)

// hgDrpyAPIDomains 是接口请求（第一段/第二段）的域名白名单（drpys requestJson）。
var hgDrpyAPIDomains = []string{"fqnovel.com", "snssdk.com"}

// hgDrpyCDNDomains 是最终媒体地址的域名白名单（drpys 媒体段 checkedUrl）。
var hgDrpyCDNDomains = []string{"qznovelvod.com", "fqnovelvod.com", "douyinvod.com"}

// hgDrpyDownloadQualities 是 drpys download-quality.js 支持的清晰度档位。
var hgDrpyDownloadQualities = []string{"auto", "1080p", "720p"}

// resolveHongguoDrpyMedia 走 drpys 两段式链路解析红果本集媒体。
// quality 取值 auto/1080p/720p（对齐 drpys normalizeDownloadQuality）。
func (downloader *Downloader) resolveHongguoDrpyMedia(ctx context.Context, videoID, quality string) (providerMedia, error) {
	requestedQuality, err := hgDrpyNormalizeDownloadQuality(quality)
	if err != nil {
		return providerMedia{}, err
	}
	if !hongguoNumericID.MatchString(videoID) {
		return providerMedia{}, errors.New("红果视频 ID 无效")
	}
	payload, err := hgDrpyVideoModelPayload(videoID)
	if err != nil {
		return providerMedia{}, err
	}
	var firstBody map[string]any
	if hongguoPlaybackV5 {
		// 【+231：V5 协议栈升级，对齐 Amor5207/lvguo-tv v2.0.8】
		// 2026-11-23 起红果服务端再次收紧 V5 取流校验：旧精简 Medusa（3 签名头、
		// 22 字段 query、无 klink_egdi）一律返回 HTTP 200 空 body，原 hgV5SignAndFetch
		// 与其 GET video_tab 回退全部失效（沙箱实网 6 形态探测确认全空）。
		// v2.0.8 用完整设备注册（含 klink_egdi + app_alert_check 激活）、扩展 Medusa
		// + 25 位 sec_device_token、9 安全头、36 字段 query 解决。已把其纯 Go 签名栈
		// 作为独立子包 native/core/hgv5 引入，并在沙箱实网验证 code=0 + 23KB video_model。
		// 这里优先走新栈；仅当它没有给出可用 video_model 时才回退旧 v5 / Argus 链路，
		// 保证新协议失效时行为不比升级前差。解析层/fallback 第二段/选档全部复用。
		firstBody, err = hgv5.FetchModel(ctx, videoID)
		if err == nil && !hgv5ModelUsable(firstBody, videoID) {
			err = errors.New("v2.0.8 V5 栈返回空模型")
		}
		if err != nil {
			// 回退：原 v5 签名栈（含换号编排），与升级前完全一致。
			firstBody, _, err = hongguoAnonPlayback(ctx, downloader, func(ctx context.Context, identity hongguoAnonDevice) (map[string]any, error) {
				return downloader.hgV5SignAndFetch(ctx, videoID, identity)
			})
		}
	} else {
		firstBody, err = downloader.hgDrpyVideoModelAt(ctx, payload)
	}
	if err != nil {
		return providerMedia{}, err
	}
	fallback, err := hgDrpyFallbackFromModel(firstBody, videoID)
	if err != nil {
		return providerMedia{}, err
	}
	// 第二段只带 UA（drpys: requestJson(fallback, { headers: { 'User-Agent': VIDEO_UA } })）。
	secondBody, err := hgDrpyRequestJSON(ctx, http.MethodGet, fallback, map[string]string{"User-Agent": hgDrpyVideoUA}, nil)
	if err != nil {
		return providerMedia{}, err
	}
	info, err := hgDrpyVideoInfo(secondBody)
	if err != nil {
		return providerMedia{}, err
	}
	media, selectErr := hgDrpySelectMedia(info, videoID, requestedQuality)
	if selectErr == nil {
		return media, nil
	}
	// 【+234 / 2026-12-15：bytevc2-only 时的兼容编码补查】
	//
	// 移植自 N3urda/hongguoTV 0.16.36（commit 1727044b，issue #206/#213）：
	// 红果默认下发的 video_list 可能整组都是 bytevc2（字节私有编码，只有官方 App
	// 的解码器能解），选档层按设计过滤后就会报「本集暂未提供兼容的 H.264/HEVC 片源」。
	// 上游发现同一个 fallback_api 追加查询参数即可协商出通用编码：
	//   codec_type=1 → h265（HEVC）
	//   codec_type=3 → bytevc1
	// 【本项目实测 2026-12-15】第 1 集 base 5 档全 bytevc2 → codec_type=1 返回 5 档
	// h265（最高 1280x720），codec_type=3 返回 5 档 bytevc1。
	// 仅当「档位非空但全部是不兼容编码」时才补查，其余失败原因（无档位、密钥无效、
	// 域名不符等）不做无谓的额外请求。
	if hgDrpyOnlyAppCodec(info) {
		if negotiated, err := hgDrpyNegotiateCodec(ctx, fallback, videoID, requestedQuality); err == nil {
			return negotiated, nil
		}
	}
	return providerMedia{}, selectErr
}

// hgDrpyOnlyAppCodec 判断该模型里的档位是否全是 App 私有编码（codecRank >= 2，
// 如 bytevc2）。没有任何档位时返回 false——那不是「编码不兼容」，补查没有意义。
func hgDrpyOnlyAppCodec(info map[string]any) bool {
	rows := hgDrpyMediaRows(info)
	if len(rows) == 0 {
		return false
	}
	for _, row := range rows {
		if row.codecRank < 2 {
			return false
		}
	}
	return true
}

// hgDrpyNegotiateCodec 依次用 codec_type=1 / 3 请求同一个 fallback_api，尝试拿到
// 设备可解码的 H.264/HEVC 档位。与 drpys 第二段同源（同一 URL、同 UA），只是多一个
// 查询参数；返回任一可用选档即止。
func hgDrpyNegotiateCodec(ctx context.Context, fallback, videoID, requestedQuality string) (providerMedia, error) {
	var lastErr error
	for _, codec := range []string{"1", "3"} {
		target, err := hgDrpyWithCodecType(fallback, codec)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := hgDrpyRequestJSON(ctx, http.MethodGet, target, map[string]string{"User-Agent": hgDrpyVideoUA}, nil)
		if err != nil {
			lastErr = err
			continue
		}
		info, err := hgDrpyVideoInfo(body)
		if err != nil {
			lastErr = err
			continue
		}
		media, err := hgDrpySelectMedia(info, videoID, requestedQuality)
		if err == nil {
			return media, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("本集暂未提供兼容的 H.264/HEVC 片源")
	}
	return providerMedia{}, lastErr
}

// hgDrpyWithCodecType 在 fallback URL 上设置 codec_type 查询参数（保留其余参数）。
func hgDrpyWithCodecType(rawURL, codec string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	query := parsed.Query()
	query.Set("codec_type", codec)
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// hgv5ModelUsable 判断 v2.0.8 栈返回的响应是否真的含本集 video_model。
// 只做「有没有 model」的轻量判定，具体解析仍交给 hgDrpyFallbackFromModel，
// 避免两处解析逻辑分叉。
func hgv5ModelUsable(response map[string]any, videoID string) bool {
	if response == nil {
		return false
	}
	data, _ := response["data"].(map[string]any)
	entry, _ := data[videoID].(map[string]any)
	if entry == nil {
		return false
	}
	model := entry["video_model"]
	if encoded, ok := model.(string); ok {
		model = hgDrpyJSONBody(encoded)
	}
	m, _ := model.(map[string]any)
	return m != nil && len(m) > 0
}

// hgDrpyVideoModelAt 第一段：按端点池依次尝试 multi_video_model。
//
// 【设备身份】2026-10-30 起 iid/device_id 不再是随便合成就能用：随机身份一律
// HTTP 200 空 body，只有 device_register 注册出来的身份才可能拿到数据（详见
// provider_hongguo_anon_device.go）。取号与换号重试统一由 hongguoAnonPlayback 编排。
//
// 默认池内只有一个端点，行为与改造前完全一致；池内有多端点时，
// 某个端点失败会换下一个继续，并对该 (线路, 端点) 组合记账
// （连续失败达阈值后冷却期内跳过，详见 provider_hongguo_health.go）。
// 记账只消费真实取流请求的结果，不额外发起探测。
func (downloader *Downloader) hgDrpyVideoModelAt(ctx context.Context, payload []byte) (map[string]any, error) {
	body, _, err := hongguoAnonPlayback(ctx, downloader, func(ctx context.Context, identity hongguoAnonDevice) (map[string]any, error) {
		return downloader.hgDrpyVideoModelWith(ctx, payload, identity)
	})
	return body, err
}

// hgDrpyVideoModelWith 用指定设备身份跑一遍端点池。
func (downloader *Downloader) hgDrpyVideoModelWith(ctx context.Context, payload []byte, identity hongguoAnonDevice) (map[string]any, error) {
	var lastErr error
	for _, api := range hongguoDrpyHosts {
		key := hongguoHostKey(hongguoRouteDrpy, api)
		if hongguoRoutesHealth.skip(key, time.Now()) {
			continue
		}
		signedURL, headers := hgDrpySignedVideoRequestWithDevice(payload, time.Now(), api, identity.InstallID, identity.DeviceID)
		// 【真签名接入（+186）】旧的 6 神签名里 x-argus/x-ladon 只是 base64(时间戳)
		// 占位，x-gorgon/x-helios/x-medusa 是伪造头；2026-11-11 起服务端对播放模型
		// 校验真签名，这一组头会被判不可信并静默返回 200 空体。保留 URL/UA/query/
		// body（branch 抖动与设备身份都不动），只把签名头换成 551 Argus/Ladon 真签名。
		// query 已由 hgDrpySignedVideoRequestWithDevice 定稿，签名必须基于这份最终 URL。
		if hongguoPlaybackRealSignature {
			headers = hongguoPlaybackHeadersForURL(signedURL, payload, headers)
		}
		body, err := hgDrpyRequestJSON(ctx, http.MethodPost, signedURL, headers, payload)
		if err == nil {
			hongguoRoutesHealth.noteOK(key)
			return body, nil
		}
		hongguoRoutesHealth.noteFail(key, time.Now(), hongguoClassifyFailure(err))
		lastErr = err
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
	}
	if lastErr == nil {
		lastErr = errors.New("红果取址端点均不可用")
	}
	return nil, lastErr
}

// hgDrpyVideoModelPayload 构造第一段请求体（drpys fetchAppPlayUrl 的 payload 字面量）。
func hgDrpyVideoModelPayload(videoID string) ([]byte, error) {
	payload := map[string]any{
		"biz_param": map[string]any{
			"detail_page_version":       0,
			"device_level":              3,
			"disable_digg_stat":         false,
			"need_all_video_definition": true,
			"need_mp4_align":            false,
			"use_os_player":             false,
			"use_server_dns":            false,
			"video_platform":            1024,
		},
		"mixed_video_id_map": map[string]any{
			hgDrpyMixedVideoType: []string{videoID},
		},
	}
	return json.Marshal(payload)
}

// hgDrpyFallbackFromModel 从第一段响应解析 fallback_api（drpys parseFallback）。
func hgDrpyFallbackFromModel(response map[string]any, videoID string) (string, error) {
	if hgDrpyResponseCode(response) != 0 {
		return "", errors.New("App 接口暂未提供本集播放信息")
	}
	data, _ := response["data"].(map[string]any)
	entry, _ := data[videoID].(map[string]any)
	if entry == nil {
		return "", errors.New("App 接口未返回所选分集，已停止取址")
	}
	model := entry["video_model"]
	if encoded, ok := model.(string); ok {
		model = hgDrpyJSONBody(encoded)
	}
	modelMap, _ := model.(map[string]any)
	if modelMap == nil {
		return "", errors.New("App 接口未返回所选分集，已停止取址")
	}
	fallback := hgDrpyParseFallback(modelMap["fallback_api"])
	if fallback == "" {
		return "", errors.New("App 接口未返回本集片源地址")
	}
	return fallback, nil
}

// hgDrpyVideoInfo 从第二段响应取 video_info.data（drpys 的 Code/code 双重校验）。
func hgDrpyVideoInfo(response map[string]any) (map[string]any, error) {
	if hgDrpyResponseCode(response) != 0 {
		return nil, errors.New("App 接口暂未提供本集播放信息")
	}
	videoInfo, _ := response["video_info"].(map[string]any)
	if videoInfo == nil || hgDrpyResponseCode(videoInfo) != 0 {
		return nil, errors.New("App 接口暂未提供本集播放信息")
	}
	info, _ := videoInfo["data"].(map[string]any)
	if info == nil {
		return nil, errors.New("App 接口未返回本集片源模型")
	}
	return info, nil
}

// hgDrpyResponseCode 读取 drpys 的 Code || code 业务码（缺失按 0）。
func hgDrpyResponseCode(response map[string]any) int {
	for _, key := range []string{"Code", "code"} {
		if value, ok := response[key]; ok {
			if number, ok := hgDrpyNumber(value); ok {
				return int(number)
			}
		}
	}
	return 0
}

// hgDrpyParseFallback 实现 drpys parseFallback：value?.fallback_api || value。
func hgDrpyParseFallback(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		if nested, ok := typed["fallback_api"].(string); ok {
			return strings.TrimSpace(nested)
		}
	}
	return ""
}

// hgDrpyJSONBody 对应 drpys jsonBody：解析失败返回 nil。
func hgDrpyJSONBody(value string) any {
	var parsed any
	if err := json.Unmarshal([]byte(value), &parsed); err != nil {
		return nil
	}
	return parsed
}

// hgDrpySelectMedia 按 drpys 策略选档并组装 variants。
func hgDrpySelectMedia(info map[string]any, videoID, requestedQuality string) (providerMedia, error) {
	rows := hgDrpyMediaRows(info)
	filtered := make([]hgDrpyMediaRow, 0, len(rows))
	for _, row := range rows {
		if row.codecRank >= 2 || !hgDrpyMeetsDownloadQuality(row.width, row.height, requestedQuality) {
			continue
		}
		filtered = append(filtered, row)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if requestedQuality == "auto" {
			if filtered[i].codecRank != filtered[j].codecRank {
				return filtered[i].codecRank < filtered[j].codecRank
			}
			return filtered[i].pixels > filtered[j].pixels
		}
		shortI := hgDrpyShortSide(filtered[i].width, filtered[i].height)
		shortJ := hgDrpyShortSide(filtered[j].width, filtered[j].height)
		if shortI != shortJ {
			return shortI < shortJ
		}
		return filtered[i].codecRank < filtered[j].codecRank
	})
	if len(filtered) == 0 {
		if requestedQuality == "auto" {
			return providerMedia{}, errors.New("本集暂未提供兼容的 H.264/HEVC 片源")
		}
		return providerMedia{}, fmt.Errorf("本集暂无尺寸可确认且满足 %s 的 H.264/HEVC 片源，未降级", requestedQuality)
	}
	var keySeed []byte
	if seed, ok := info["key_seed"].(string); ok && strings.TrimSpace(seed) != "" {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(seed))
		if err != nil {
			return providerMedia{}, errors.New("App 接口返回的片源密钥种子无效")
		}
		keySeed = decoded
	}
	var variants []providerMedia
	seen := map[string]bool{}
	var lastErr error
	for _, row := range filtered {
		spade := hgDrpyFirstString(row.item["spade_a"], hgDrpyNestedString(row.item, "encrypt_info", "spade_a"))
		var contentKey []byte
		if spade != "" {
			key, err := hgDrpyContentKey(spade)
			if err != nil {
				lastErr = err
				continue
			}
			contentKey = key
		}
		for _, candidate := range hgDrpyURLCandidates(row.item) {
			if candidate == "" {
				continue
			}
			mediaURL, err := hgDrpyResolveMediaURL(candidate, keySeed)
			if err != nil {
				lastErr = err
				continue
			}
			contentKeyHex := ""
			if len(contentKey) > 0 {
				contentKeyHex = fmt.Sprintf("%x", contentKey)
			}
			identity := mediaURL + ":" + contentKeyHex
			if seen[identity] {
				continue
			}
			seen[identity] = true
			qualityNumber := 0
			if requestedQuality == "auto" {
				qualityNumber = hgDrpyFirstNumber(row.quality)
				if qualityNumber == 0 {
					qualityNumber = hgDrpyShortSide(row.width, row.height)
				}
			} else {
				qualityNumber, _ = strconv.Atoi(strings.TrimSuffix(requestedQuality, "p"))
			}
			variants = append(variants, providerMedia{
				URL:      mediaURL,
				Referer:  hgDrpyMediaReferer,
				CENCKey:  contentKey,
				Quality:  qualityNumber,
				Variants: nil,
			})
		}
	}
	if len(variants) == 0 {
		if lastErr != nil {
			return providerMedia{}, fmt.Errorf("本集片源地址或密钥无法解析：%v", publicError(lastErr))
		}
		return providerMedia{}, errors.New("本集片源地址或密钥无法解析")
	}
	selected := variants[0]
	selected.Variants = append([]providerMedia(nil), variants...)
	return selected, nil
}

// hgDrpyMediaRow 是 drpys 选档逻辑中的一行（item + 解析出的编码/清晰度/尺寸）。
type hgDrpyMediaRow struct {
	item      map[string]any
	codec     string
	codecRank int
	quality   string
	pixels    int
	width     int
	height    int
}

// hgDrpyMediaRows 把 video_list（map 或 list）展开为选档行（drpys Object.values 语义）。
func hgDrpyMediaRows(info map[string]any) []hgDrpyMediaRow {
	list := info["video_list"]
	var items []any
	switch typed := list.(type) {
	case map[string]any:
		// drpys 用 Object.values，顺序不敏感（后面有稳定排序）。
		items = make([]any, 0, len(typed))
		for _, value := range typed {
			items = append(items, value)
		}
	case []any:
		items = typed
	}
	rows := make([]hgDrpyMediaRow, 0, len(items))
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item == nil {
			continue
		}
		if hgDrpyFirstString(item["main_url"], item["backup_url"], item["backup_url_list"]) == "" && len(hgDrpyURLCandidates(item)) == 0 {
			continue
		}
		meta, _ := item["video_meta"].(map[string]any)
		if meta == nil {
			meta = map[string]any{}
		}
		codec := strings.ToLower(hgDrpyFirstString(item["codec_type"], meta["codec_type"]))
		codecRank := 2
		switch codec {
		case "h264", "avc", "avc1":
			codecRank = 0
		case "hevc", "h265", "hvc1", "hev1", "bytevc1":
			codecRank = 1
		}
		quality := hgDrpyFirstString(item["quality_desc"], item["definition"], item["height"], item["vheight"], meta["definition"])
		width, height := 0, 0
		for _, pair := range [][2]any{
			{item["vwidth"], item["vheight"]},
			{item["width"], item["height"]},
			{meta["vwidth"], meta["vheight"]},
			{meta["width"], meta["height"]},
		} {
			candidateWidth, okWidth := hgDrpyPositiveInt(pair[0])
			candidateHeight, okHeight := hgDrpyPositiveInt(pair[1])
			if okWidth && okHeight {
				width, height = candidateWidth, candidateHeight
				break
			}
		}
		pixels := 0
		if width > 0 && height > 0 {
			if width < height {
				pixels = width
			} else {
				pixels = height
			}
		} else {
			pixels = hgDrpyFirstNumber(quality)
		}
		rows = append(rows, hgDrpyMediaRow{
			item: item, codec: codec, codecRank: codecRank,
			quality: quality, pixels: pixels, width: width, height: height,
		})
	}
	return rows
}

// hgDrpyURLCandidates 汇总 drpys 的 URL 候选顺序：main_url、backup_url、backup_url_list。
func hgDrpyURLCandidates(item map[string]any) []string {
	var candidates []string
	if main, ok := item["main_url"].(string); ok && strings.TrimSpace(main) != "" {
		candidates = append(candidates, strings.TrimSpace(main))
	}
	if backup, ok := item["backup_url"].(string); ok && strings.TrimSpace(backup) != "" {
		candidates = append(candidates, strings.TrimSpace(backup))
	}
	switch list := item["backup_url_list"].(type) {
	case []any:
		for _, value := range list {
			if address, ok := value.(string); ok && strings.TrimSpace(address) != "" {
				candidates = append(candidates, strings.TrimSpace(address))
			}
		}
	case string:
		if strings.TrimSpace(list) != "" {
			candidates = append(candidates, strings.TrimSpace(list))
		}
	}
	return candidates
}

// hgDrpyResolveMediaURL 解出最终 CDN 地址并过域名白名单（drpys decryptSpadeUrl/cleanUrl/checkedUrl）。
func hgDrpyResolveMediaURL(candidate string, keySeed []byte) (string, error) {
	var media string
	if len(keySeed) > 0 {
		decrypted, err := hgDrpyDecryptSpadeURL(candidate, keySeed)
		if err != nil {
			return "", err
		}
		media = decrypted
	} else {
		media = hgDrpyCleanURL(candidate)
	}
	return hgDrpyCheckedURL(media, hgDrpyCDNDomains)
}

// hgDrpyCleanURL 对应 drpys cleanUrl：反转义常见的转义斜杠/与号。
func hgDrpyCleanURL(value string) string {
	cleaned := strings.TrimSpace(value)
	cleaned = strings.ReplaceAll(cleaned, `\/`, "/")
	cleaned = strings.ReplaceAll(cleaned, `\u0026`, "&")
	cleaned = strings.ReplaceAll(cleaned, "&amp;", "&")
	return cleaned
}

// hgDrpyCheckedURL 对应 drpys checkedUrl：https、无凭据、端口 443、域名白名单。
func hgDrpyCheckedURL(value string, domains []string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "", errors.New("App 片源地址格式无效")
	}
	if parsed.User != nil || (parsed.Port() != "" && parsed.Port() != "443") {
		return "", errors.New("App 片源返回了不受支持的服务地址")
	}
	host := parsed.Hostname()
	for _, domain := range domains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return parsed.String(), nil
		}
	}
	return "", errors.New("App 片源返回了不受支持的服务地址")
}

// hgDrpyNormalizeDownloadQuality 对应 drpys normalizeDownloadQuality。
func hgDrpyNormalizeDownloadQuality(value string) (string, error) {
	if value == "" {
		value = "auto"
	}
	for _, quality := range hgDrpyDownloadQualities {
		if value == quality {
			return value, nil
		}
	}
	return "", errors.New("下载清晰度无效，请选择自动、1080p 或 720p")
}

// hgDrpyMeetsDownloadQuality 对应 drpys meetsDownloadQuality：
// auto 全放过；指定档位要求短边 >= 档位数（尺寸缺失不过）。
func hgDrpyMeetsDownloadQuality(width, height int, quality string) bool {
	if quality == "auto" {
		return true
	}
	threshold, err := strconv.Atoi(strings.TrimSuffix(quality, "p"))
	if err != nil {
		return false
	}
	if width <= 0 || height <= 0 {
		return false
	}
	short := width
	if height < short {
		short = height
	}
	return short >= threshold
}

// hgDrpyShortSide 取短边（drpys Math.min(width, height)）。
func hgDrpyShortSide(width, height int) int {
	if width <= 0 || height <= 0 {
		return 0
	}
	if height < width {
		return height
	}
	return width
}

// hgDrpyFirstString 实现 drpys str(a || b || ...) 的链式取值（空则下一个）。
func hgDrpyFirstString(values ...any) string {
	for _, value := range values {
		if text := hgDrpyStringOf(value); text != "" {
			return text
		}
	}
	return ""
}

// hgDrpyStringOf 对应 drpys str()：null→空串，其余 String() 后 trim。
func hgDrpyStringOf(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return strings.TrimSpace(typed.String())
	case float64:
		return strings.TrimSpace(strconv.FormatFloat(typed, 'f', -1, 64))
	case bool:
		return strconv.FormatBool(typed)
	default:
		return strings.TrimSpace(fmt.Sprint(typed))
	}
}

// hgDrpyNestedString 取嵌套 map 的字符串字段（drpys item.encrypt_info?.spade_a）。
func hgDrpyNestedString(item map[string]any, keys ...string) string {
	current := item
	for index, key := range keys {
		value, ok := current[key]
		if !ok {
			return ""
		}
		if index == len(keys)-1 {
			return hgDrpyStringOf(value)
		}
		next, ok := value.(map[string]any)
		if !ok {
			return ""
		}
		current = next
	}
	return ""
}

// hgDrpyNumber 解析 JSON 数字/数字字符串为 float64。
func hgDrpyNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Float64()
		return number, err == nil
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case string:
		number, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return number, err == nil
	default:
		return 0, false
	}
}

// hgDrpyPositiveInt 解析正整数（drpys Number.isFinite && > 0）。
func hgDrpyPositiveInt(value any) (int, bool) {
	number, ok := hgDrpyNumber(value)
	if !ok || number <= 0 {
		return 0, false
	}
	return int(number), true
}

// hgDrpyFirstNumber 取字符串中第一段数字（drpys quality.match(/\d+/)?.[0]）。
func hgDrpyFirstNumber(value string) int {
	match := hongguoQualityNumber.FindString(value)
	if match == "" {
		return 0
	}
	number, err := strconv.Atoi(match)
	if err != nil {
		return 0
	}
	return number
}

// hgDrpyRequestJSON 发请求并解析 JSON（drpys requestJson 的最小必要语义）：
// 域名白名单、不自动跟随重定向（GET 最多 4 跳且每跳过白名单，POST 遇跳转拒绝）、
// 响应体限 2MB、非 200 报错。
func hgDrpyRequestJSON(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (map[string]any, error) {
	currentURL := rawURL
	for redirects := 0; redirects < 4; redirects++ {
		checked, err := hgDrpyCheckedURL(currentURL, hgDrpyAPIDomains)
		if err != nil {
			return nil, err
		}
		currentURL = checked
		request, err := http.NewRequestWithContext(ctx, method, currentURL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		client := &http.Client{
			Timeout: hgDrpyMediaTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		response, err := client.Do(request)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("App 片源网络请求失败，请稍后重试")
		}
		if response.Body != nil {
			limited := io.LimitReader(response.Body, 2*1024*1024)
			payload, readErr := io.ReadAll(limited)
			response.Body.Close()
			if readErr != nil {
				return nil, errors.New("App 片源响应读取失败")
			}
			switch response.StatusCode {
			case http.StatusOK:
				// 设备级风控：HTTP 200 但内容为空。不判的话会掉进 JSON 解析失败，
				// 被归成 parse（"不会自愈"，30 分钟冷却）而非 risk（1 分钟）。
				if err := hongguoMediaBodyOrRisk(payload); err != nil {
					return nil, err
				}
				var parsed map[string]any
				decoder := json.NewDecoder(bytes.NewReader(payload))
				decoder.UseNumber()
				if err := decoder.Decode(&parsed); err != nil || parsed == nil {
					return nil, errors.New("App 接口未返回有效数据")
				}
				return parsed, nil
			case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
				// drpys：签名体不重发到跳转目标；POST 遇跳转直接拒绝。
				if method == http.MethodPost {
					return nil, errors.New("App 接口发生不支持的跳转")
				}
				location := response.Header.Get("Location")
				if location == "" {
					return nil, errors.New("App 接口发生不支持的跳转")
				}
				next, err := url.Parse(location)
				if err != nil {
					return nil, errors.New("App 片源地址格式无效")
				}
				currentURL = request.URL.ResolveReference(next).String()
				continue
			default:
				return nil, fmt.Errorf("App 片源请求失败（HTTP %d）", response.StatusCode)
			}
		}
		response.Body.Close()
	}
	return nil, errors.New("App 片源跳转次数过多")
}
