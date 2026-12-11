package lvguoplay

// all_items 目录接口：取一部剧的完整数字分集 ID 列表。
//
// 【上游来源与方法】移植自 tsukiyo-zero/hongguotv 在 2026-11-27 的修复
// （commit 83d6359「详情改用 App 目录接口，恢复完整分集与播放」）。
// 背景：官网详情页 hongguoduanju.com/detail 的 _ROUTER_DATA.seriesDetail.vid_list
// 自 11-27 起只返回前 3 集（渐进加载），且 vid 从纯数字变成 `v1_xxx` 前缀，
// 播放接口不认这种 ID，旧的纯数字校验会把正常分集判成「分集数据异常」。
// 该 commit 改用 App 目录接口 GET /reading/bookapi/directory/all_items/v/
// 返回 data.item_data_list[].item_id（完整数字分集 id，实测 110 集），是当前
// 唯一完整且可播放的分集来源；网页 vid_list 降为兜底。
//
// 本文件复用本包已有的 V5 设备身份（playbackIdentity）与签名器
// （sign.NewPlaybackSigner + SignMobileV5，与 video_tab 同一套协议栈），
// 请求参数对齐 videotab.go，只把 path 换成 all_items、book_id 换成目标剧 ID，
// 沙箱实网验证：HTTP 200 code=0，item_data_list 110 集，item_id 为纯数字。
//
// 纯标准库实现，不改动既有取流/解析/健康度逻辑。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"duanjuapp/native/core/hgv5/sign"
)

const allItemsEndpoint = "https://api5-normal-sinfonlineb.fqnovel.com/reading/bookapi/directory/all_items/v/"

var allItemsHTTPClient = &http.Client{
	Timeout:       12 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
	},
}

// FetchAllItems 取 bookID（红果 series_id）的完整数字分集 ID 列表。
// 返回的顺序即剧集顺序（item_data_list 原生顺序，通常是第 1 集到末集）。
// 任一步失败都返回 error；调用方负责决定是否回退到网页 vid_list。
func FetchAllItems(ctx context.Context, bookID string) ([]string, error) {
	if !validID(bookID) {
		return nil, errors.New("剧集编号无效")
	}
	d, err := playbackIdentity(ctx)
	if err != nil {
		return nil, err
	}
	p := sign.Params{
		{K: "device_platform", V: "android"}, {K: "os", V: "android"}, {K: "ssmix", V: "a"},
		{K: "cdid", V: d.cdid}, {K: "channel", V: "vivo_8662_64"},
		{K: "aid", V: "8662"}, {K: "app_name", V: "novelread"},
		{K: "version_code", V: "74332"}, {K: "version_name", V: "7.4.3.32"},
		{K: "manifest_version_code", V: "74332"}, {K: "update_version_code", V: "74332"},
		{K: "resolution", V: "1920*1080"}, {K: "dpi", V: "280"},
		{K: "device_type", V: "PGT-AN10"}, {K: "device_brand", V: "HONOR"},
		{K: "language", V: "zh"}, {K: "os_api", V: "31"}, {K: "os_version", V: "12"},
		{K: "ac", V: "wifi"}, {K: "host_abi", V: "arm64-v8a"},
		{K: "iid", V: d.installID}, {K: "device_id", V: d.deviceID},
		{K: "book_id", V: bookID},
	}
	if d.egdi != "" {
		p = p.Set("klink_egdi", d.egdi)
	}
	signer, err := sign.NewPlaybackSigner(d.deviceID, "7.4.3.32")
	if err != nil {
		return nil, err
	}
	signed, err := signer.SignMobileV5(allItemsEndpoint, p, nil, time.Now().UnixMilli(), nil)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, signed.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", videoTabUA)
	req.Header.Set("Accept", "application/json")
	for _, h := range signed.Headers {
		if h[0] == "Content-Type" || h[0] == "x-ss-stub" {
			continue
		}
		req.Header.Set(h[0], h[1])
	}
	resp, err := allItemsHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("all_items HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, playMaxJSONBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > playMaxJSONBytes {
		return nil, errors.New("all_items 响应过大")
	}
	return parseAllItemsIDs(body)
}

// parseAllItemsIDs 解析 all_items 响应体，提取 data.item_data_list[].item_id。
// 抽成纯函数便于单测（喂固定 JSON），不依赖网络与签名。
func parseAllItemsIDs(body []byte) ([]string, error) {
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&root) != nil {
		return nil, errors.New("all_items 响应格式异常")
	}
	if code := root["code"]; code != nil && fmt.Sprint(code) != "0" {
		return nil, fmt.Errorf("all_items 错误码 %v", code)
	}
	data, _ := root["data"].(map[string]any)
	rows, _ := data["item_data_list"].([]any)
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		item, _ := row.(map[string]any)
		id := asString(item["item_id"])
		// 分集 ID 必须是纯数字（与下游 hongguoNumericID 校验一致）；
		// 跳过空值与非数字项，避免把 v1_ 前缀等无效 ID 带进取流链路。
		if id == "" || !validID(id) {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, errors.New("all_items 未返回有效分集")
	}
	return ids, nil
}
